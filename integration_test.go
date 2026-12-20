package libpq_test

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"testing"
	"time"
	"unsafe"

	pq "git.tuxbase.com/bigpod/pggolib-c"
)

type liveDB struct {
	t    *testing.T
	conn *pq.PGconn
}

func liveString(t *testing.T, s string) *byte {
	p := pq.CString(s)
	t.Cleanup(func() { pq.Free(unsafe.Pointer(p)) })
	return p
}

func liveConnect(t *testing.T) *liveDB {
	t.Helper()
	dsn := os.Getenv("LIBPQ_TEST_DSN")
	if dsn == "" {
		t.Skip("set LIBPQ_TEST_DSN to run PostgreSQL integration tests")
	}

	// Expand either a URI or a keyword DSN before applying the connection timeout.
	keys := [...]*byte{liveString(t, "dbname"), liveString(t, "connect_timeout"), nil}
	values := [...]*byte{liveString(t, dsn), liveString(t, "5"), nil}
	c := pq.PQconnectdbParams(&keys[0], &values[0], 1)
	if c == nil {
		t.Fatal("PQconnectdbParams returned nil")
	}
	t.Cleanup(func() { pq.PQfinish(c) })
	if pq.PQstatus(c) != pq.CONNECTION_OK {
		t.Fatal(pq.GoString(pq.PQerrorMessage(c)))
	}
	db := &liveDB{t, c}
	db.exec("SET statement_timeout = '15s'", pq.PGRES_COMMAND_OK)
	return db
}

func (db *liveDB) check(ok bool, op string) {
	db.t.Helper()
	if !ok {
		db.t.Fatalf("%s failed: %s", op, pq.GoString(pq.PQerrorMessage(db.conn)))
	}
}

func (db *liveDB) result(r *pq.PGresult, want pq.ExecStatusType) *pq.PGresult {
	db.t.Helper()
	db.check(r != nil, "expected a result")
	db.t.Cleanup(func() { pq.PQclear(r) })
	if got := pq.PQresultStatus(r); got != want {
		db.t.Fatalf("got %s, want %s: %s", pq.GoString(pq.PQresStatus(got)),
			pq.GoString(pq.PQresStatus(want)), pq.GoString(pq.PQresultErrorMessage(r)))
	}
	return r
}

func (db *liveDB) exec(sql string, want pq.ExecStatusType) *pq.PGresult {
	db.t.Helper()
	return db.result(pq.PQexec(db.conn, liveString(db.t, sql)), want)
}

func (db *liveDB) nonblocking() {
	db.t.Helper()
	db.check(pq.PQsetnonblocking(db.conn, 1) == 0 && pq.PQisnonblocking(db.conn) == 1, "PQsetnonblocking")
}

func waitLive(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (db *liveDB) get() *pq.PGresult {
	db.t.Helper()
	waitLive(db.t, "query result", func() bool {
		flushed := pq.PQflush(db.conn)
		db.check(flushed >= 0, "PQflush")
		db.check(pq.PQconsumeInput(db.conn) == 1, "PQconsumeInput")
		return flushed == 0 && pq.PQisBusy(db.conn) == 0
	})
	return pq.PQgetResult(db.conn)
}

func (db *liveDB) next(want pq.ExecStatusType) *pq.PGresult {
	db.t.Helper()
	return db.result(db.get(), want)
}

func (db *liveDB) end() {
	db.t.Helper()
	if r := db.get(); r != nil {
		defer pq.PQclear(r)
		db.t.Fatalf("unexpected extra result: %s", pq.GoString(pq.PQresStatus(pq.PQresultStatus(r))))
	}
}

func TestLivePrepared(t *testing.T) {
	db := liveConnect(t)
	name := liveString(t, "binary_params")
	sql := liveString(t, "SELECT $1::int4 + 1 AS answer, $2::text AS label, $3::bytea AS payload")
	db.result(pq.PQprepare(db.conn, name, sql, 3, nil), pq.PGRES_COMMAND_OK)
	desc := db.result(pq.PQdescribePrepared(db.conn, name), pq.PGRES_COMMAND_OK)
	if pq.PQnparams(desc) != 3 || pq.PQnfields(desc) != 3 || pq.GoString(pq.PQfname(desc, 0)) != "answer" {
		t.Fatal("wrong prepared statement metadata")
	}
	for i, typ := range []pq.Oid{23, 25, 17} { // int4, text, bytea
		if pq.PQparamtype(desc, int32(i)) != typ || pq.PQftype(desc, int32(i)) != typ {
			t.Fatalf("wrong parameter or result type at index %d, want OID %d", i, typ)
		}
	}

	// The parameter array contains C pointers only. Include a NULL and an embedded NUL.
	payload := pq.Malloc(3)
	defer pq.Free(payload)
	copy(unsafe.Slice((*byte)(payload), 3), []byte{0xff, 0, 1})
	args := [...]*byte{liveString(t, "41"), nil, (*byte)(payload)}
	lengths := [...]int32{0, 0, 3}
	formats := [...]int32{0, 0, 1}
	r := db.result(pq.PQexecPrepared(db.conn, name, 3, &args[0], &lengths[0], &formats[0], 1), pq.PGRES_TUPLES_OK)
	if pq.PQntuples(r) != 1 || pq.PQbinaryTuples(r) != 1 || pq.PQgetisnull(r, 0, 1) != 1 {
		t.Fatal("expected one binary row with a NULL label")
	}
	for col, want := range map[int32][]byte{0: {0, 0, 0, 42}, 2: {0xff, 0, 1}} {
		got := unsafe.Slice(pq.PQgetvalue(r, 0, col), pq.PQgetlength(r, 0, col))
		if !bytes.Equal(got, want) {
			t.Fatalf("column %d = %x, want %x", col, got, want)
		}
	}
	if pq.SupportsVersion(170000) {
		db.result(pq.PQclosePrepared(db.conn, name), pq.PGRES_COMMAND_OK)
		r := db.result(pq.PQdescribePrepared(db.conn, name), pq.PGRES_FATAL_ERROR)
		if code := pq.GoString(pq.PQresultErrorField(r, pq.PG_DIAG_SQLSTATE)); code != "26000" {
			t.Fatalf("describing a closed statement returned SQLSTATE %q, want 26000", code)
		}
	}
}

func TestLiveAsyncRows(t *testing.T) {
	for _, size := range []int32{1, 2} {
		t.Run(fmt.Sprintf("rows_%d", size), func(t *testing.T) {
			if size > 1 && !pq.SupportsVersion(170000) {
				t.Skip("chunked rows require libpq 17")
			}
			db := liveConnect(t)
			db.nonblocking()
			sql := liveString(t, "SELECT generate_series(1, 5)")
			db.check(pq.PQsendQuery(db.conn, sql) == 1, "PQsendQuery")
			status := pq.PGRES_SINGLE_TUPLE
			if size == 1 {
				db.check(pq.PQsetSingleRowMode(db.conn) == 1, "PQsetSingleRowMode")
			} else {
				db.check(pq.PQsetChunkedRowsMode(db.conn, size) == 1, "PQsetChunkedRowsMode")
				status = pq.PGRES_TUPLES_CHUNK
			}
			for start := int32(1); start <= 5; start += size {
				r := db.next(status)
				want := min(size, 6-start)
				if n := pq.PQntuples(r); n != want {
					t.Fatalf("received %d rows, want %d", n, want)
				}
				for i := int32(0); i < want; i++ {
					if got := pq.GoString(pq.PQgetvalue(r, i, 0)); got != strconv.Itoa(int(start+i)) {
						t.Fatalf("row %d = %q", start+i, got)
					}
				}
			}
			if n := pq.PQntuples(db.next(pq.PGRES_TUPLES_OK)); n != 0 {
				t.Fatalf("final result contains %d extra rows", n)
			}
			db.end()
		})
	}
}

func TestLivePipeline(t *testing.T) {
	if !pq.SupportsVersion(140000) {
		t.Skip("pipeline mode requires libpq 14")
	}
	db := liveConnect(t)
	db.nonblocking()
	c := db.conn
	db.check(pq.PQenterPipelineMode(c) == 1 && pq.PQpipelineStatus(c) == pq.PQ_PIPELINE_ON, "enter pipeline")
	send := func(sql string) {
		t.Helper()
		db.check(pq.PQsendQueryParams(c, liveString(t, sql), 0, nil, nil, nil, nil, 0) == 1, "PQsendQueryParams")
	}
	send("SELECT 1 / 0")
	send("SELECT 2")
	db.check(pq.PQpipelineSync(c) == 1, "PQpipelineSync")
	name := liveString(t, "after_sync")
	sql := liveString(t, "SELECT $1::int4 + 1")
	arg := liveString(t, "41")
	db.check(pq.PQsendPrepare(c, name, sql, 1, nil) == 1, "PQsendPrepare")
	db.check(pq.PQsendDescribePrepared(c, name) == 1, "PQsendDescribePrepared")
	db.check(pq.PQsendQueryPrepared(c, name, 1, &arg, nil, nil, 0) == 1, "PQsendQueryPrepared")
	db.check(pq.PQsendFlushRequest(c) == 1, "PQsendFlushRequest")
	if pq.SupportsVersion(170000) {
		db.check(pq.PQsendPipelineSync(c) == 1, "PQsendPipelineSync")
	} else {
		db.check(pq.PQpipelineSync(c) == 1, "PQpipelineSync")
	}

	// Each query has a nil result delimiter. A sync point has none before the next query.
	failed := db.next(pq.PGRES_FATAL_ERROR)
	if code := pq.GoString(pq.PQresultErrorField(failed, pq.PG_DIAG_SQLSTATE)); code != "22012" {
		t.Fatalf("division by zero returned SQLSTATE %q, want 22012", code)
	}
	if pq.PQpipelineStatus(c) != pq.PQ_PIPELINE_ABORTED {
		t.Fatal("expected an aborted pipeline after division by zero")
	}
	db.end()
	db.next(pq.PGRES_PIPELINE_ABORTED)
	db.end()
	db.next(pq.PGRES_PIPELINE_SYNC)
	db.next(pq.PGRES_COMMAND_OK)
	db.end()
	if n := pq.PQnparams(db.next(pq.PGRES_COMMAND_OK)); n != 1 {
		t.Fatalf("prepared statement after sync has %d parameters, want 1", n)
	}
	db.end()
	r := db.next(pq.PGRES_TUPLES_OK)
	if got := pq.GoString(pq.PQgetvalue(r, 0, 0)); got != "42" {
		t.Fatalf("query after sync returned %q, want 42", got)
	}
	db.end()
	db.next(pq.PGRES_PIPELINE_SYNC)
	db.end()
	db.check(pq.PQexitPipelineMode(c) == 1 && pq.PQpipelineStatus(c) == pq.PQ_PIPELINE_OFF, "exit pipeline")
}

func TestLiveCopy(t *testing.T) {
	db := liveConnect(t)
	db.exec("CREATE TEMP TABLE pq_copy (id int, value text)", pq.PGRES_COMMAND_OK)
	db.exec("COPY pg_temp.pq_copy FROM STDIN", pq.PGRES_COPY_IN)
	// Split a row across writes, including a NULL and an escaped tab.
	for _, part := range []string{"2\t\\N\n1\tone", "\\ttwo\n"} {
		db.check(pq.PQputCopyData(db.conn, liveString(t, part), int32(len(part))) == 1, "PQputCopyData")
	}
	db.check(pq.PQputCopyEnd(db.conn, nil) == 1, "PQputCopyEnd")
	finish := func() {
		t.Helper()
		if got := pq.GoString(pq.PQcmdTuples(db.next(pq.PGRES_COMMAND_OK))); got != "2" {
			t.Fatalf("COPY processed %q rows, want 2", got)
		}
		db.end()
	}
	finish()

	db.exec("COPY (SELECT * FROM pg_temp.pq_copy ORDER BY id) TO STDOUT", pq.PGRES_COPY_OUT)
	db.nonblocking()
	read := func() (string, int32) {
		t.Helper()
		var buf *byte
		var n int32
		waitLive(t, "COPY data", func() bool {
			db.check(pq.PQconsumeInput(db.conn) == 1, "PQconsumeInput")
			n = pq.PQgetCopyData(db.conn, &buf, 1)
			return n != 0
		})
		if n < 0 {
			return "", n
		}
		defer pq.PQfreemem(unsafe.Pointer(buf))
		return string(unsafe.Slice(buf, n)), n
	}
	for _, want := range []string{"1\tone\\ttwo\n", "2\t\\N\n"} {
		if got, n := read(); got != want {
			t.Fatalf("COPY returned %d and %q, want %q", n, got, want)
		}
	}
	if _, n := read(); n != -1 {
		t.Fatalf("PQgetCopyData returned %d at end, want -1", n)
	}
	finish()
}

func TestLiveNotify(t *testing.T) {
	listener := liveConnect(t)
	sender := liveConnect(t)
	channel := fmt.Sprintf("libpq_test_%d", pq.PQbackendPID(listener.conn))
	listener.exec("LISTEN "+channel, pq.PGRES_COMMAND_OK)
	listener.nonblocking()
	const payload = "payload 'with quotes'"
	args := [...]*byte{liveString(t, channel), liveString(t, payload)}
	sql := liveString(t, "SELECT pg_notify($1, $2)")
	sender.result(pq.PQexecParams(sender.conn, sql, 2, nil, &args[0], nil, nil, 0), pq.PGRES_TUPLES_OK)

	var n *pq.PGnotify
	waitLive(t, "notification", func() bool {
		listener.check(pq.PQconsumeInput(listener.conn) == 1, "PQconsumeInput")
		n = pq.PQnotifies(listener.conn)
		return n != nil
	})
	defer pq.PQfreeNotify(n)
	if pq.GoString(n.Relname) != channel || n.BePid != pq.PQbackendPID(sender.conn) || pq.GoString(n.Extra) != payload {
		t.Fatalf("unexpected notification %q from %d with payload %q", pq.GoString(n.Relname), n.BePid, pq.GoString(n.Extra))
	}
}

func TestLiveLargeObject(t *testing.T) {
	db := liveConnect(t)
	c := db.conn
	// An early failure closes the connection and rolls back the object creation.
	db.exec("BEGIN", pq.PGRES_COMMAND_OK)
	oid := pq.Lo_create(c, 0)
	db.check(oid != 0, "lo_create")
	fd := pq.Lo_open(c, oid, pq.INV_READ|pq.INV_WRITE)
	db.check(fd >= 0, "lo_open")
	data := []byte{0, 0xff, 1, 2}
	db.check(pq.Lo_write(c, fd, &data[0], uintptr(len(data))) == int32(len(data)), "lo_write")
	db.check(pq.Lo_tell(c, fd) == int32(len(data)), "lo_tell")
	db.check(pq.Lo_truncate(c, fd, 3) == 0, "lo_truncate")
	db.check(pq.Lo_lseek(c, fd, 0, io.SeekStart) == 0, "lo_lseek")
	buf := make([]byte, len(data))
	if n := pq.Lo_read(c, fd, &buf[0], uintptr(len(buf))); n != 3 || !bytes.Equal(buf[:n], data[:3]) {
		t.Fatalf("lo_read returned %d bytes in %x, want %x", n, buf, data[:3])
	}

	// Large objects are sparse. Exercise the high bits without transferring gigabytes.
	const offset = 1<<32 + 17
	db.check(pq.Lo_lseek64(c, fd, offset, io.SeekStart) == offset, "lo_lseek64")
	db.check(pq.Lo_tell64(c, fd) == offset, "lo_tell64")
	db.check(pq.Lo_truncate64(c, fd, offset+1) == 0, "lo_truncate64")
	db.check(pq.Lo_lseek64(c, fd, 0, io.SeekEnd) == offset+1, "lo_lseek64 end")
	db.check(pq.Lo_close(c, fd) == 0, "lo_close")
	db.check(pq.Lo_unlink(c, oid) == 1, "lo_unlink")
	db.exec("ROLLBACK", pq.PGRES_COMMAND_OK)
}

func TestLiveAsyncCancel(t *testing.T) {
	if !pq.SupportsVersion(170000) {
		t.Skip("asynchronous cancellation requires libpq 17")
	}
	db := liveConnect(t)
	c := db.conn
	if pq.GoString(pq.PQgetvalue(db.exec("SHOW track_activities", pq.PGRES_TUPLES_OK), 0, 0)) != "on" {
		t.Skip("track_activities is required to observe the running query")
	}
	observer := liveConnect(t)
	cancel := pq.PQcancelCreate(c)
	if cancel == nil {
		t.Fatal("PQcancelCreate returned nil")
	}
	defer pq.PQcancelFinish(cancel)
	db.nonblocking()
	db.check(pq.PQsendQuery(c, liveString(t, "SELECT pg_sleep(12)")) == 1, "PQsendQuery")
	// Avoid racing the query's arrival at the server or relying on a fixed sleep.
	sql := liveString(t, fmt.Sprintf("SELECT state FROM pg_stat_activity WHERE pid = %d", pq.PQbackendPID(c)))
	waitLive(t, "pg_sleep to start", func() bool {
		db.check(pq.PQflush(c) >= 0, "PQflush")
		r := pq.PQexec(observer.conn, sql)
		observer.check(r != nil, "query pg_stat_activity")
		defer pq.PQclear(r)
		observer.check(pq.PQresultStatus(r) == pq.PGRES_TUPLES_OK, "query pg_stat_activity")
		return pq.PQntuples(r) == 1 && pq.GoString(pq.PQgetvalue(r, 0, 0)) == "active"
	})

	if pq.PQcancelStart(cancel) != 1 {
		t.Fatal(pq.GoString(pq.PQcancelErrorMessage(cancel)))
	}
	deadline := pq.PQgetCurrentTimeUSec() + 5_000_000
	for status := pq.PGRES_POLLING_WRITING; status != pq.PGRES_POLLING_OK; status = pq.PQcancelPoll(cancel) {
		var read, write int32
		switch status {
		case pq.PGRES_POLLING_READING:
			read = 1
		case pq.PGRES_POLLING_WRITING:
			write = 1
		default:
			t.Fatalf("PQcancelPoll returned %v: %s", status, pq.GoString(pq.PQcancelErrorMessage(cancel)))
		}
		if pq.PQgetCurrentTimeUSec() >= deadline || pq.PQsocketPoll(pq.PQcancelSocket(cancel), read, write, deadline) <= 0 {
			t.Fatalf("cancel socket failed or timed out: %s", pq.GoString(pq.PQcancelErrorMessage(cancel)))
		}
	}
	if pq.PQcancelStatus(cancel) != pq.CONNECTION_OK {
		t.Fatal(pq.GoString(pq.PQcancelErrorMessage(cancel)))
	}
	r := db.next(pq.PGRES_FATAL_ERROR)
	if code := pq.GoString(pq.PQresultErrorField(r, pq.PG_DIAG_SQLSTATE)); code != "57014" {
		t.Fatalf("canceled query returned SQLSTATE %q, want 57014", code)
	}
	db.end()
	pq.PQcancelReset(cancel)
	if status := pq.PQcancelStatus(cancel); status != pq.CONNECTION_ALLOCATED {
		t.Fatalf("cancel status after reset = %v, want CONNECTION_ALLOCATED", status)
	}
	db.exec("SELECT 1", pq.PGRES_TUPLES_OK)
}
