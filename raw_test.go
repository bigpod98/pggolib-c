package libpq_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	pq "github.com/bigpod98/pggolib-c"
)

func TestVersions(t *testing.T) {
	t.Logf("libpq headers %d, runtime %d", pq.HeaderVersion, pq.PQlibVersion())
	if want := os.Getenv("LIBPQ_TEST_MAJOR"); want != "" {
		for source, version := range map[string]int32{"headers": pq.HeaderVersion, "runtime": pq.PQlibVersion()} {
			if strconv.Itoa(int(version)/10000) != want {
				t.Errorf("libpq %s version %d, expected major %s", source, version, want)
			}
		}
	}
	if pq.PQlibVersion() < 140000 {
		t.Fatal("libpq 14 or newer is required")
	}
	if pq.SupportsVersion(190000) {
		if pq.PQgetThreadLock() == nil {
			t.Error("expected libpq's default thread lock")
		}
	} else {
		defer func() {
			if recover() == nil {
				t.Error("missing version guard for PQgetThreadLock")
			}
		}()
		pq.PQgetThreadLock()
	}
}

func TestConninfo(t *testing.T) {
	defaults := pq.PQconndefaults()
	if defaults == nil {
		t.Fatal("no connection defaults")
	}
	pq.PQconninfoFree(defaults)
	var msg *byte
	opts := pq.PQconninfoParse(liveString(t, "dbname='space here' port=5433"), &msg)
	if opts == nil {
		defer pq.PQfreemem(unsafe.Pointer(msg))
		t.Fatal(pq.GoString(msg))
	}
	defer pq.PQconninfoFree(opts)
	values := make(map[string]string)
	for p := opts; p.Keyword != nil; p = (*pq.PQconninfoOption)(unsafe.Add(unsafe.Pointer(p), unsafe.Sizeof(*p))) {
		values[pq.GoString(p.Keyword)] = pq.GoString(p.Val)
	}
	if values["dbname"] != "space here" || values["port"] != "5433" {
		t.Fatal("incorrect parsed options")
	}
	bad := liveString(t, "this_option_does_not_exist=a")
	if parsed := pq.PQconninfoParse(bad, &msg); parsed != nil {
		pq.PQconninfoFree(parsed)
		t.Fatal("invalid option accepted")
	}
	defer pq.PQfreemem(unsafe.Pointer(msg))
	if pq.GoString(msg) == "" || pq.PQping(bad) != pq.PQPING_NO_ATTEMPT {
		t.Fatal("missing option diagnostics")
	}
}

func TestConversions(t *testing.T) {
	if pq.GoString(pq.PQresStatus(pq.PGRES_COMMAND_OK)) != "PGRES_COMMAND_OK" {
		t.Error("unexpected status name")
	}
	if pq.Atooid(liveString(t, "4294967295")) != pq.OID_MAX {
		t.Error("unsigned OID conversion failed")
	}
	enc := pq.Pg_char_to_encoding(liveString(t, "UTF8"))
	if pq.Pg_valid_server_encoding_id(enc) != 1 || pq.GoString(pq.Pg_encoding_to_char(enc)) != "UTF8" {
		t.Fatal("UTF8 encoding lookup failed")
	}
	s := liveString(t, "界")
	if pq.PQmblen(s, enc) != 3 || pq.PQmblenBounded(s, enc) != 3 || pq.PQdsplen(s, enc) != 2 {
		t.Error("unexpected UTF8 byte or display width")
	}
	if pq.GoString(nil) != "" {
		t.Error("nil string")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("CString silently truncated text")
		}
	}()
	pq.CString("x\x00y")
}

func TestResultAndPrinting(t *testing.T) {
	src := pq.PQmakeEmptyPGresult(nil, pq.PGRES_TUPLES_OK)
	if src == nil {
		t.Fatal("cannot allocate PGresult")
	}
	defer pq.PQclear(src)
	name := liveString(t, "col")
	attr := pq.PGresAttDesc{Name: name, Tableid: 123, Columnid: 2, Typid: 25, Typlen: -1, Atttypmod: -1}
	if pq.PQsetResultAttrs(src, 1, &attr) == 0 || pq.PQsetvalue(src, 0, 0, liveString(t, "value"), 5) == 0 {
		t.Fatal("failed to fill result")
	}
	r := pq.PQcopyResult(src, pq.PG_COPYRES_TUPLES)
	if r == nil {
		t.Fatal("copy failed")
	}
	defer pq.PQclear(r)
	if pq.PQfnumber(r, name) != 0 || pq.PQftable(r, 0) != 123 || pq.PQftablecol(r, 0) != 2 || pq.PQfformat(r, 0) != 0 || pq.PQfsize(r, 0) != -1 || pq.PQfmod(r, 0) != -1 {
		t.Fatal("incorrect column metadata")
	}
	if pq.PQresultAlloc(r, 16) == nil || pq.PQresultMemorySize(r) < 16 {
		t.Fatal("missing result storage")
	}
	path := filepath.Join(t.TempDir(), "out")
	f, err := pq.Fopen(path, "w")
	if err != nil {
		t.Fatal(err)
	}
	sep := liveString(t, "|")
	pq.PQprint(f, r, &pq.PQprintOpt{Header: 1, FieldSep: sep})
	pq.PQdisplayTuples(r, f, 0, sep, 1, 1)
	pq.PQprintTuples(r, f, 1, 1, 8)
	if err = pq.Fclose(f); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Count(data, []byte("value")) != 3 {
		t.Fatalf("print output %q, error %v", data, err)
	}
}

func TestLiveEscaping(t *testing.T) {
	db := liveConnect(t)
	c := db.conn
	db.exec("SET standard_conforming_strings=on", pq.PGRES_COMMAND_OK)
	data := []byte{0, 255, '\'', 92}
	var n uintptr
	escaped := pq.PQescapeByteaConn(c, &data[0], uintptr(len(data)), &n)
	db.check(escaped != nil && n > 0, "escape bytea")
	defer pq.PQfreemem(unsafe.Pointer(escaped))
	raw := pq.PQunescapeBytea(escaped, &n)
	db.check(raw != nil, "unescape bytea")
	defer pq.PQfreemem(unsafe.Pointer(raw))
	if !bytes.Equal(unsafe.Slice(raw, n), data) {
		t.Error("binary data changed")
	}
	const input = "a'b\"c"
	s := liveString(t, input)
	literal := pq.PQescapeLiteral(c, s, uintptr(len(input)))
	defer pq.PQfreemem(unsafe.Pointer(literal))
	id := pq.PQescapeIdentifier(c, s, uintptr(len(input)))
	defer pq.PQfreemem(unsafe.Pointer(id))
	db.check(literal != nil && id != nil, "quote")
	r := db.exec("SELECT "+pq.GoString(literal)+" AS "+pq.GoString(id), pq.PGRES_TUPLES_OK)
	if pq.GoString(pq.PQfname(r, 0)) != input || pq.GoString(pq.PQgetvalue(r, 0, 0)) != input {
		t.Fatal("quote round trip failed")
	}
	var out [2*len(input) + 1]byte
	var failed int32
	written := pq.PQescapeStringConn(c, &out[0], s, uintptr(len(input)), &failed)
	if failed != 0 || string(out[:written]) != strings.ReplaceAll(input, "'", "''") {
		t.Fatal("escape string failed")
	}
}

func TestLiveTraceAndDiagnostics(t *testing.T) {
	db := liveConnect(t)
	c := db.conn
	path := filepath.Join(t.TempDir(), "trace")
	f, err := pq.Fopen(path, "w")
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if err := pq.Fclose(f); err != nil {
				t.Error(err)
			}
		}()
		pq.PQtrace(c, f)
		defer pq.PQuntrace(c)
		pq.PQsetTraceFlags(c, pq.PQTRACE_SUPPRESS_TIMESTAMPS)
		pq.PQsetErrorVerbosity(c, pq.PQERRORS_VERBOSE)
		pq.PQsetErrorContextVisibility(c, pq.PQSHOW_CONTEXT_ALWAYS)
		r := db.exec("SELECT 1/0", pq.PGRES_FATAL_ERROR)
		msg := pq.PQresultVerboseErrorMessage(r, pq.PQERRORS_VERBOSE, pq.PQSHOW_CONTEXT_ALWAYS)
		defer pq.PQfreemem(unsafe.Pointer(msg))
		if !strings.Contains(pq.GoString(msg), "22012") {
			t.Fatal("missing SQLSTATE")
		}
	}()
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("SELECT 1/0")) {
		t.Fatalf("missing query in trace, error %v", err)
	}
}

func TestLivePortal(t *testing.T) {
	db := liveConnect(t)
	c := db.conn
	db.exec("BEGIN", pq.PGRES_COMMAND_OK)
	name := liveString(t, "pq_cursor")
	db.exec("DECLARE pq_cursor CURSOR FOR SELECT 42 AS answer", pq.PGRES_COMMAND_OK)
	desc := db.result(pq.PQdescribePortal(c, name), pq.PGRES_COMMAND_OK)
	if pq.GoString(pq.PQfname(desc, 0)) != "answer" {
		t.Fatal("portal metadata missing")
	}
	db.check(pq.PQsendDescribePortal(c, name) == 1, "describe portal")
	if pq.PQnfields(db.next(pq.PGRES_COMMAND_OK)) != 1 {
		t.Fatal("expected one column")
	}
	db.end()
	if pq.SupportsVersion(170000) {
		db.result(pq.PQclosePortal(c, name), pq.PGRES_COMMAND_OK)
		db.exec("DECLARE pq_cursor CURSOR FOR SELECT 42", pq.PGRES_COMMAND_OK)
		db.check(pq.PQsendClosePortal(c, name) == 1, "close portal")
		db.next(pq.PGRES_COMMAND_OK)
		db.end()
		db.result(pq.PQprepare(c, name, liveString(t, "SELECT 1"), 0, nil), pq.PGRES_COMMAND_OK)
		db.check(pq.PQsendClosePrepared(c, name) == 1, "close prepared statement")
		db.next(pq.PGRES_COMMAND_OK)
		db.end()
	}
	db.exec("ROLLBACK", pq.PGRES_COMMAND_OK)
}

func TestLiveFastPath(t *testing.T) {
	db := liveConnect(t)
	r := db.exec("SELECT 'pg_catalog.int4pl(integer,integer)'::regprocedure::oid", pq.PGRES_TUPLES_OK)
	id := pq.Atooid(pq.PQgetvalue(r, 0, 0))
	if id == pq.InvalidOid || pq.GoString(pq.PQcmdStatus(r)) != "SELECT 1" || pq.PQoidValue(r) != pq.InvalidOid || pq.GoString(pq.PQoidStatus(r)) != "" {
		t.Fatal("unexpected command metadata")
	}
	// Supply one int4 via the native union integer, the other in wire format.
	buf := pq.Malloc(4)
	defer pq.Free(buf)
	copy(unsafe.Slice((*byte)(buf), 4), []byte{0, 0, 0, 2})
	args := [...]pq.PQArgBlock{pq.IntArg(40), pq.BufferArg(buf, 4)}
	var sum, n int32
	db.result(pq.PQfn(db.conn, int32(id), &sum, &n, 1, &args[0], 2), pq.PGRES_COMMAND_OK)
	if sum != 42 || n != 4 {
		t.Fatalf("sum %d, length %d", sum, n)
	}
}

func TestLiveObjectFiles(t *testing.T) {
	db := liveConnect(t)
	c := db.conn
	dir := t.TempDir()
	input := filepath.Join(dir, "input")
	output := filepath.Join(dir, "output")
	data := []byte("file\x00contents")
	if err := os.WriteFile(input, data, 0600); err != nil {
		t.Fatal(err)
	}
	db.exec("BEGIN", pq.PGRES_COMMAND_OK)
	oid := pq.Lo_creat(c, pq.INV_READ|pq.INV_WRITE)
	db.check(oid != 0 && pq.Lo_unlink(c, oid) == 1, "create and remove object")
	src := liveString(t, input)
	db.check(pq.Lo_import(c, src) != 0, "import")
	db.check(pq.Lo_import_with_oid(c, src, oid) == oid, "import with OID")
	db.check(pq.Lo_export(c, oid, liveString(t, output)) == 1, "export")
	got, err := os.ReadFile(output)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("object file %q, error %v", got, err)
	}
	db.exec("ROLLBACK", pq.PGRES_COMMAND_OK)
}

func TestLiveLegacyCopy(t *testing.T) {
	db := liveConnect(t)
	c := db.conn
	db.exec("CREATE TEMP TABLE pq_legacy (n int)", pq.PGRES_COMMAND_OK)
	db.exec("COPY pg_temp.pq_legacy FROM STDIN", pq.PGRES_COPY_IN)
	db.check(pq.PQputline(c, liveString(t, "1\n")) == 0, "legacy putline")
	db.check(pq.PQputnbytes(c, liveString(t, "2\n"), 2) == 0, "legacy putnbytes")
	db.check(pq.PQendcopy(c) == 0, "legacy end input")
	db.exec("COPY (SELECT n FROM pg_temp.pq_legacy ORDER BY n) TO STDOUT", pq.PGRES_COPY_OUT)
	var buf [16]byte
	db.check(pq.PQgetline(c, &buf[0], 16) == 0 && pq.GoString(&buf[0]) == "1", "legacy getline")
	read := func() int32 {
		var n int32
		waitLive(t, "legacy COPY output", func() bool {
			n = pq.PQgetlineAsync(c, &buf[0], 16)
			if n == 0 {
				db.check(pq.PQconsumeInput(c) == 1, "consume COPY data")
			}
			return n != 0
		})
		return n
	}
	db.check(read() == 2 && string(buf[:2]) == "2\n", "legacy async line")
	db.check(pq.PQendcopy(c) == 0, "legacy end output")
}

func TestSupportsVersion(t *testing.T) {
	for _, v := range []int32{140000, 150000, 160000, 170000, 180000, 190000, 200000} {
		if pq.SupportsVersion(v) != (pq.HeaderVersion >= v && pq.PQlibVersion() >= v) {
			t.Errorf("wrong availability for version %d with headers %d and runtime %d", v, pq.HeaderVersion, pq.PQlibVersion())
		}
	}
}
