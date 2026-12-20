package libpq

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strings"
	"unsafe"
)

// Formats for Param.Format and the resultFormat argument of query helpers.
const (
	FormatText   int32 = 0
	FormatBinary int32 = 1
)

// Param is one positional query parameter. Its zero value is SQL NULL.
type Param struct {
	// Type is the PostgreSQL type OID. Zero asks the server to infer the
	// type. Prepared statements already have parameter types and ignore Type.
	Type Oid
	// Format is FormatText or FormatBinary. Binary data must use the
	// PostgreSQL wire representation of the parameter type.
	Format int32
	// Data is nil for SQL NULL. A non-nil, zero-length slice is an empty
	// value. Text must not contain NUL bytes or a trailing terminator.
	Data []byte
}

// Connect opens a connection using a libpq connection string. On success
// the caller must call PQfinish. Connect releases failed connections itself.
func Connect(conninfo string) (*PGconn, error) {
	if err := checkString("connection string", conninfo); err != nil {
		return nil, err
	}
	info := CString(conninfo)
	defer Free(unsafe.Pointer(info))
	conn := PQconnectdb(info)
	if conn == nil {
		return nil, errors.New("libpq: PQconnectdb returned no connection")
	}
	if PQstatus(conn) != CONNECTION_OK {
		err := connectionError(conn)
		PQfinish(conn)
		return nil, err
	}
	return conn, nil
}

func checkString(kind, s string) error {
	if len(s) >= math.MaxInt32 {
		return fmt.Errorf("libpq: %s too long", kind)
	}
	if strings.IndexByte(s, 0) >= 0 {
		return fmt.Errorf("libpq: %s contains NUL", kind)
	}
	return nil
}

func connectionError(conn *PGconn) error {
	msg := strings.TrimSpace(GoString(PQerrorMessage(conn)))
	if msg == "" {
		msg = "operation failed"
	}
	return errors.New("libpq: " + msg)
}

// Exec runs a simple query with PQexec. A Go error means no result was
// obtained. SQL errors are returned as results with a nil Go error. Check
// PQresultStatus and PQresultErrorMessage, and call PQclear on every
// non-nil result, including error results.
func Exec(conn *PGconn, query string) (*PGresult, error) {
	args, err := makeQueryArgs(conn, query, nil, FormatText)
	if err != nil {
		return nil, err
	}
	defer args.free()
	return queryResult(conn, PQexec(conn, args.command))
}

// ExecParams runs one parameterized command with PQexecParams. resultFormat
// selects FormatText or FormatBinary for all columns. As with Exec, inspect
// PQresultStatus for SQL errors and call PQclear on every non-nil result.
func ExecParams(conn *PGconn, query string, params []Param, resultFormat int32) (*PGresult, error) {
	args, err := makeQueryArgs(conn, query, params, resultFormat)
	if err != nil {
		return nil, err
	}
	defer args.free()
	return queryResult(conn, PQexecParams(conn, args.command, args.count, args.types,
		args.values, args.lengths, args.formats, resultFormat))
}

// ExecPrepared runs a prepared statement by name ("" for the unnamed
// statement). resultFormat selects FormatText or FormatBinary. As with Exec,
// inspect PQresultStatus for SQL errors and PQclear every non-nil result.
func ExecPrepared(conn *PGconn, name string, params []Param, resultFormat int32) (*PGresult, error) {
	args, err := makeQueryArgs(conn, name, params, resultFormat)
	if err != nil {
		return nil, err
	}
	defer args.free()
	return queryResult(conn, PQexecPrepared(conn, args.command, args.count,
		args.values, args.lengths, args.formats, resultFormat))
}

func queryResult(conn *PGconn, res *PGresult) (*PGresult, error) {
	if res == nil {
		return nil, connectionError(conn)
	}
	return res, nil
}

// SendQueryParams sends a command with the same parameters as ExecParams.
// The caller may reuse params on return. A nil error means libpq accepted
// the command. Retrieve results with PQgetResult, inspect PQresultStatus for
// SQL errors, and PQclear each result. Outside pipeline mode, keep calling
// PQgetResult until it returns nil before sending another command.
func SendQueryParams(conn *PGconn, query string, params []Param, resultFormat int32) error {
	args, err := makeQueryArgs(conn, query, params, resultFormat)
	if err != nil {
		return err
	}
	defer args.free()
	if PQsendQueryParams(conn, args.command, args.count, args.types,
		args.values, args.lengths, args.formats, resultFormat) == 0 {
		return connectionError(conn)
	}
	return nil
}

// SendQueryPrepared sends a prepared statement with the same arguments as
// ExecPrepared. As with SendQueryParams, the caller may reuse params on return
// and must retrieve, check for SQL errors, and PQclear each result.
func SendQueryPrepared(conn *PGconn, name string, params []Param, resultFormat int32) error {
	args, err := makeQueryArgs(conn, name, params, resultFormat)
	if err != nil {
		return err
	}
	defer args.free()
	if PQsendQueryPrepared(conn, args.command, args.count,
		args.values, args.lengths, args.formats, resultFormat) == 0 {
		return connectionError(conn)
	}
	return nil
}

type queryArgs struct {
	command *byte
	count   int32
	types   *Oid
	values  **byte
	lengths *int32
	formats *int32
}

func (a queryArgs) free() {
	Free(unsafe.Pointer(a.command))
	Free(unsafe.Pointer(a.values))
}

func makeQueryArgs(conn *PGconn, command string, params []Param, resultFormat int32) (queryArgs, error) {
	if conn == nil {
		return queryArgs{}, errors.New("libpq: nil connection")
	}
	if err := checkString("query or statement name", command); err != nil {
		return queryArgs{}, err
	}
	if resultFormat != FormatText && resultFormat != FormatBinary {
		return queryArgs{}, errors.New("libpq: invalid result format")
	}
	n := len(params)
	if n == 0 {
		return queryArgs{command: CString(command)}, nil
	}
	if n > PQ_QUERY_PARAM_MAX_LIMIT {
		return queryArgs{}, fmt.Errorf("libpq: too many parameters (maximum %d)", PQ_QUERY_PARAM_MAX_LIMIT)
	}

	// Place the char* vector and all values in one C allocation. Reserve a
	// terminator even for empty binary values so they have a non-NULL address.
	vectorSize := n * int(unsafe.Sizeof((*byte)(nil)))
	size := vectorSize
	for i, p := range params {
		if p.Format != FormatText && p.Format != FormatBinary {
			return queryArgs{}, fmt.Errorf("libpq: invalid format for parameter $%d", i+1)
		}
		if p.Data == nil {
			continue
		}
		if len(p.Data) >= math.MaxInt32-size {
			return queryArgs{}, errors.New("libpq: parameter data too long")
		}
		if p.Format == FormatText && bytes.IndexByte(p.Data, 0) >= 0 {
			return queryArgs{}, fmt.Errorf("libpq: text parameter $%d contains NUL", i+1)
		}
		size += len(p.Data) + 1
	}

	// libpq only reads the pointer-free metadata during the call.
	types := make([]Oid, n)
	lengths := make([]int32, n)
	formats := make([]int32, n)
	buf := Malloc(uintptr(size))
	if buf == nil {
		return queryArgs{}, errors.New("libpq: could not allocate parameter data")
	}
	raw := unsafe.Slice((*byte)(buf), size)
	clear(raw[:vectorSize])
	values := unsafe.Slice((**byte)(buf), n)
	data := raw[vectorSize:]
	for i, p := range params {
		types[i], lengths[i], formats[i] = p.Type, int32(len(p.Data)), p.Format
		if p.Data != nil {
			values[i] = &data[0]
			copy(data, p.Data)
			data[len(p.Data)] = 0
			data = data[len(p.Data)+1:]
		}
	}
	return queryArgs{command: CString(command), count: int32(n), types: &types[0],
		values: &values[0], lengths: &lengths[0], formats: &formats[0]}, nil
}

// Value copies a field at a zero-based row and column. The bytes are in the
// format reported by PQfformat and remain valid after PQclear. SQL NULL
// returns (nil, nil). An empty value returns a non-nil, zero-length slice.
func Value(res *PGresult, row, column int32) ([]byte, error) {
	if res == nil {
		return nil, errors.New("libpq: nil result")
	}
	if row < 0 || row >= PQntuples(res) || column < 0 || column >= PQnfields(res) {
		return nil, fmt.Errorf("libpq: row %d or column %d out of range", row, column)
	}
	if PQgetisnull(res, row, column) != 0 {
		return nil, nil
	}
	p := PQgetvalue(res, row, column)
	n := PQgetlength(res, row, column)
	if p == nil || n < 0 {
		return nil, errors.New("libpq: invalid field data")
	}
	return bytes.Clone(unsafe.Slice(p, n)), nil
}
