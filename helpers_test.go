package libpq

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"unsafe"
)

const invalidConninfo = "libpq_test_unknown_option=1"

func TestConnectErrors(t *testing.T) {
	for _, info := range []string{invalidConninfo, invalidConninfo + "\x00ignored"} {
		conn, err := Connect(info)
		if conn != nil {
			PQfinish(conn)
			t.Fatal("Connect returned a failed handle")
		}
		if err == nil || (strings.Contains(info, "\x00") && !strings.Contains(err.Error(), "NUL")) {
			t.Errorf("Connect(%q) error = %v", info, err)
		}
	}
}

// Parsing an unknown option yields a real, failed handle without any I/O.
func failedHelperConn(t *testing.T) *PGconn {
	t.Helper()
	info := CString(invalidConninfo)
	defer Free(unsafe.Pointer(info))
	conn := PQconnectdb(info)
	if conn == nil {
		t.Fatal("PQconnectdb returned nil")
	}
	t.Cleanup(func() { PQfinish(conn) })
	return conn
}

func TestQueryHelperErrors(t *testing.T) {
	conn := failedHelperConn(t)
	if res, err := Exec(nil, "SELECT 1"); res != nil || err == nil {
		t.Errorf("Exec(nil) = %p, %v", res, err)
	}
	if res, err := Exec(conn, "SELECT 1"); res != nil || err == nil {
		t.Errorf("Exec on failed connection = %p, %v", res, err)
	}
	if err := SendQueryParams(conn, "SELECT 1", nil, FormatText); err == nil {
		t.Error("send on failed connection succeeded")
	}
	_, execErr := Exec(conn, "SELECT 1\x00")
	_, preparedErr := ExecPrepared(conn, "s\x00", nil, FormatText)
	_, paramErr := ExecParams(conn, "SELECT $1", []Param{{Data: []byte{'a', 0}}}, FormatText)
	for _, err := range []error{execErr, preparedErr, paramErr,
		SendQueryParams(conn, "SELECT 1\x00", nil, FormatText),
		SendQueryPrepared(conn, "s\x00", nil, FormatText)} {
		if err == nil || !strings.Contains(err.Error(), "NUL") {
			t.Errorf("expected a NUL validation error, got %v", err)
		}
	}

	// Reuse a single backing array to exceed a signed 32-bit length.
	large := make([]Param, 2048)
	chunk := make([]byte, 1<<20)
	for i := range large {
		large[i] = Param{Data: chunk, Format: FormatBinary}
	}
	for _, tc := range []struct {
		params []Param
		format int32
	}{
		{nil, -1},
		{[]Param{{Format: 2}}, FormatText},
		{make([]Param, PQ_QUERY_PARAM_MAX_LIMIT+1), FormatText},
		{large, FormatBinary},
	} {
		if args, err := makeQueryArgs(conn, "", tc.params, tc.format); err == nil {
			args.free()
			t.Errorf("accepted invalid arguments with %d parameters, result format %d", len(tc.params), tc.format)
		}
	}
}

func TestQueryParamBuffers(t *testing.T) {
	params := []Param{
		{Type: 25, Data: []byte("hello")},
		{Type: 17, Format: FormatBinary, Data: []byte{0, 0xff, 0}},
		{}, {Data: []byte{}}, {Format: FormatBinary, Data: []byte{}},
	}
	args, err := makeQueryArgs(failedHelperConn(t), "s", params, FormatBinary)
	if err != nil {
		t.Fatal(err)
	}
	defer args.free()
	if int(args.count) != len(params) || GoString(args.command) != "s" {
		t.Fatal("invalid command or parameter count")
	}
	for i, p := range params {
		ptr := unsafe.Slice(args.values, args.count)[i]
		n := unsafe.Slice(args.lengths, args.count)[i]
		if int(n) != len(p.Data) || unsafe.Slice(args.types, args.count)[i] != p.Type ||
			unsafe.Slice(args.formats, args.count)[i] != p.Format {
			t.Fatalf("incorrect metadata for parameter %d", i)
		}
		if (ptr == nil) != (p.Data == nil) || !bytes.Equal(unsafe.Slice(ptr, n), p.Data) {
			t.Errorf("incorrect data for parameter %d", i)
		}
		if p.Format == FormatText && ptr != nil && GoString(ptr) != string(p.Data) {
			t.Errorf("incorrect C string for parameter %d", i)
		}
	}
}

func TestValue(t *testing.T) {
	res := PQmakeEmptyPGresult(nil, PGRES_TUPLES_OK)
	if res == nil {
		t.Fatal("PQmakeEmptyPGresult failed")
	}
	defer PQclear(res)
	var attr PGresAttDesc
	data := []byte{0, 0xff, 1, 0}
	if PQsetResultAttrs(res, 1, &attr) == 0 ||
		PQsetvalue(res, 0, 0, &data[0], int32(len(data))) == 0 ||
		PQsetvalue(res, 1, 0, &data[0], 0) == 0 ||
		PQsetvalue(res, 2, 0, nil, -1) == 0 {
		t.Fatal("could not construct test result")
	}
	for i, want := range [][]byte{data, {}, nil} {
		got, err := Value(res, int32(i), 0)
		if err != nil || (got == nil) != (want == nil) || !bytes.Equal(got, want) {
			t.Fatalf("row %d = %#v, %v, want %#v", i, got, err, want)
		}
		if i == 0 {
			got[0]++
			if *PQgetvalue(res, 0, 0) != data[0] {
				t.Error("Value aliases PGresult data")
			}
		}
	}
	if _, err := Value(nil, 0, 0); err == nil {
		t.Error("accepted nil result")
	}
	for _, pos := range [][2]int32{{-1, 0}, {3, 0}, {0, -1}, {0, 1}} {
		if _, err := Value(res, pos[0], pos[1]); err == nil {
			t.Errorf("accepted invalid position %v", pos)
		}
	}
}

func TestQueryHelpersLive(t *testing.T) {
	dsn := os.Getenv("LIBPQ_TEST_DSN")
	if dsn == "" {
		t.Skip("set LIBPQ_TEST_DSN to run against PostgreSQL")
	}
	conn, err := Connect(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer PQfinish(conn)

	const query = "SELECT $1::text, $2, $3::text, $4::bytea"
	params := []Param{
		{Data: []byte("text")},
		{Type: 17, Format: FormatBinary, Data: []byte{1, 0, 0xff}},
		{}, {Format: FormatBinary, Data: []byte{}},
	}
	check := func(res *PGresult, err error) {
		t.Helper()
		if err != nil || res == nil {
			t.Fatalf("query returned %p, %v", res, err)
		}
		defer PQclear(res)
		if PQresultStatus(res) != PGRES_TUPLES_OK {
			t.Fatal(GoString(PQresultErrorMessage(res)))
		}
		for i, p := range params {
			got, err := Value(res, 0, int32(i))
			if err != nil || (got == nil) != (p.Data == nil) || !bytes.Equal(got, p.Data) {
				t.Errorf("column %d = %#v, %v, want %#v", i, got, err, p.Data)
			}
		}
	}
	check(ExecParams(conn, query, params, FormatBinary))
	res, err := Exec(conn, "PREPARE helper_test (text, bytea, text, bytea) AS "+query)
	if err != nil {
		t.Fatal(err)
	}
	defer PQclear(res)
	if PQresultStatus(res) != PGRES_COMMAND_OK {
		t.Fatal(GoString(PQresultErrorMessage(res)))
	}
	check(ExecPrepared(conn, "helper_test", params, FormatBinary))
	checkSend := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		check(PQgetResult(conn), nil)
		if extra := PQgetResult(conn); extra != nil {
			PQclear(extra)
			t.Fatal("unexpected extra result")
		}
	}
	checkSend(SendQueryParams(conn, query, params, FormatBinary))
	checkSend(SendQueryPrepared(conn, "helper_test", params, FormatBinary))

	res, err = Exec(conn, "SELECT 1 / 0")
	if err != nil {
		t.Fatal(err)
	}
	defer PQclear(res)
	if PQresultStatus(res) != PGRES_FATAL_ERROR || GoString(PQresultErrorField(res, PG_DIAG_SQLSTATE)) != "22012" {
		t.Error("expected division by zero as a SQL error result")
	}
}
