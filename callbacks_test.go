package libpq

import (
	"reflect"
	"testing"
	"unsafe"
)

// callbackTestConn returns a PGconn that never touches the network. An invalid
// connection option makes PQconnectdb fail while parsing, but it still returns
// a PGconn object that accepts notice hooks and event procs.
func callbackTestConn(t *testing.T) *PGconn {
	t.Helper()
	conninfo := CString("pggolib_invalid_option=1")
	defer Free(unsafe.Pointer(conninfo))
	conn := PQconnectdb(conninfo)
	if conn == nil {
		t.Fatal("PQconnectdb returned nil")
	}
	if st := PQstatus(conn); st != CONNECTION_BAD {
		PQfinish(conn)
		t.Fatalf("PQstatus = %v, want CONNECTION_BAD", st)
	}
	return conn
}

// callbackTestNotice makes libpq raise an internal notice through the notice
// hooks stored in res. Row 0 of a result without rows is out of range.
func callbackTestNotice(res *PGresult) {
	PQgetvalue(res, 0, 0)
}

func TestCallbackNoticeProcessor(t *testing.T) {
	conn := callbackTestConn(t)

	var msgs []string
	p := NewNoticeProcessor(func(message string) { msgs = append(msgs, message) })
	defer p.Release()

	prev := PQsetNoticeProcessor(conn, p.Proc(), p.Arg())
	if prev == nil {
		t.Fatal("PQsetNoticeProcessor returned nil previous processor")
	}

	res := PQmakeEmptyPGresult(conn, PGRES_COMMAND_OK)
	if res == nil {
		t.Fatal("PQmakeEmptyPGresult returned nil")
	}
	callbackTestNotice(res) // default receiver -> our processor
	PQclear(res)
	PQfinish(conn)

	if len(msgs) != 1 {
		t.Fatalf("processor called %d times, want 1: %q", len(msgs), msgs)
	}
	if msgs[0] == "" {
		t.Errorf("message = %q, expected nonempty notice", msgs[0])
	}
}

func TestCallbackNoticeReceiverOutlivesConnHook(t *testing.T) {
	conn := callbackTestConn(t)

	var got []string
	r := NewNoticeReceiver(func(res *PGresult) {
		if st := PQresultStatus(res); st != PGRES_NONFATAL_ERROR {
			t.Errorf("notice result status = %v, want PGRES_NONFATAL_ERROR", st)
		}
		got = append(got, GoString(PQresultErrorMessage(res)))
	})

	if p1, p2 := r.Proc(), (*NoticeReceiver)(nil).Proc(); p1 != p2 {
		t.Fatalf("Proc differs between adapters: %v != %v", p1, p2)
	}

	prev := PQsetNoticeReceiver(conn, r.Proc(), r.Arg())
	if prev == nil {
		t.Fatal("PQsetNoticeReceiver returned nil previous receiver")
	}
	res := PQmakeEmptyPGresult(conn, PGRES_COMMAND_OK) // captures r
	cp := PQcopyResult(res, PG_COPYRES_NOTICEHOOKS)    // copy captures r too
	if res == nil || cp == nil {
		t.Fatal("result creation failed")
	}

	// Restore the default receiver on the connection. libpq's default receiver
	// ignores its arg. The existing results still refer to r.
	PQsetNoticeReceiver(conn, prev, nil)
	PQfinish(conn)

	callbackTestNotice(res)
	callbackTestNotice(cp)
	if len(got) != 2 {
		t.Fatalf("receiver called %d times, want 2: %q", len(got), got)
	}
	for _, m := range got {
		if m == "" {
			t.Errorf("message = %q, expected nonempty notice", m)
		}
	}

	PQclear(cp)
	PQclear(res)
	r.Release() // the last referring object is gone

	if r.Arg() != nil {
		t.Error("Arg after Release is not nil")
	}
	r.Release() // idempotent
}

func TestCallbackNilArgIsNoop(t *testing.T) {
	conn := callbackTestConn(t)
	defer PQfinish(conn)

	called := false
	r := NewNoticeReceiver(func(*PGresult) { called = true })
	r.Release()

	// A released adapter yields a nil Arg. The trampoline must ignore it.
	PQsetNoticeReceiver(conn, r.Proc(), r.Arg())
	res := PQmakeEmptyPGresult(conn, PGRES_COMMAND_OK)
	callbackTestNotice(res)
	PQclear(res)
	if called {
		t.Error("released receiver was called")
	}

	// The event trampoline reports failure for a nil passThrough, so the
	// registration is rolled back.
	e := NewEventProc(func(PGEventId, unsafe.Pointer) bool { called = true; return true })
	e.Release()
	name := CString("pggolib-nil")
	defer Free(unsafe.Pointer(name))
	if ok := PQregisterEventProc(conn, e.Proc(), name, e.Arg()); ok != 0 {
		t.Error("PQregisterEventProc with nil passThrough succeeded")
	}
	if called {
		t.Error("released event proc was called")
	}
}

func TestCallbackNilFuncPanics(t *testing.T) {
	for name, f := range map[string]func(){
		"NewNoticeReceiver":  func() { NewNoticeReceiver(nil) },
		"NewNoticeProcessor": func() { NewNoticeProcessor(nil) },
		"NewEventProc":       func() { NewEventProc(nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s(nil) did not panic", name)
				}
			}()
			f()
		}()
	}
}

// TestCallbackEventLifecycle walks an event proc through register,
// instance data, result create/copy/destroy and connection destroy, all
// offline. The results outlive the connection to show why Release has to wait
// for them.
func TestCallbackEventLifecycle(t *testing.T) {
	conn := callbackTestConn(t)

	type event struct {
		id   PGEventId
		conn *PGconn
		res  *PGresult
		src  *PGresult
	}
	var events []event

	e := NewEventProc(func(id PGEventId, info unsafe.Pointer) bool {
		switch id {
		case PGEVT_REGISTER:
			ev := (*PGEventRegister)(info)
			events = append(events, event{id: id, conn: ev.Conn})
		case PGEVT_CONNRESET:
			ev := (*PGEventConnReset)(info)
			events = append(events, event{id: id, conn: ev.Conn})
		case PGEVT_CONNDESTROY:
			ev := (*PGEventConnDestroy)(info)
			events = append(events, event{id: id, conn: ev.Conn})
		case PGEVT_RESULTCREATE:
			ev := (*PGEventResultCreate)(info)
			events = append(events, event{id: id, conn: ev.Conn, res: ev.Result})
		case PGEVT_RESULTCOPY:
			ev := (*PGEventResultCopy)(info)
			events = append(events, event{id: id, src: ev.Src, res: ev.Dest})
		case PGEVT_RESULTDESTROY:
			ev := (*PGEventResultDestroy)(info)
			events = append(events, event{id: id, res: ev.Result})
		default:
			t.Errorf("unexpected event id %v", id)
		}
		return true
	})
	defer e.Release() // after every PQfinish/PQclear below

	name := CString("pggolib-test")
	defer Free(unsafe.Pointer(name))

	if ok := PQregisterEventProc(conn, e.Proc(), name, e.Arg()); ok == 0 {
		t.Fatal("PQregisterEventProc failed")
	}

	// Uniqueness: every EventProc shares one trampoline, so neither the same
	// adapter nor a different one can be registered on this conn again.
	if ok := PQregisterEventProc(conn, e.Proc(), name, e.Arg()); ok != 0 {
		t.Error("registering the same EventProc twice succeeded")
	}
	otherCalled := false
	other := NewEventProc(func(PGEventId, unsafe.Pointer) bool { otherCalled = true; return true })
	defer other.Release()
	other2 := CString("pggolib-other")
	defer Free(unsafe.Pointer(other2))
	if ok := PQregisterEventProc(conn, other.Proc(), other2, other.Arg()); ok != 0 {
		t.Error("registering a second EventProc on the same conn succeeded")
	}
	if otherCalled {
		t.Error("second EventProc was called")
	}

	// Connection instance data is keyed by the shared Proc.
	connData := CString("conn-data")
	defer Free(unsafe.Pointer(connData))
	if ok := PQsetInstanceData(conn, e.Proc(), unsafe.Pointer(connData)); ok == 0 {
		t.Error("PQsetInstanceData failed")
	}
	if got := PQinstanceData(conn, e.Proc()); got != unsafe.Pointer(connData) {
		t.Errorf("PQinstanceData = %p, want %p", got, connData)
	}

	res := PQmakeEmptyPGresult(conn, PGRES_COMMAND_OK)
	if res == nil {
		t.Fatal("PQmakeEmptyPGresult returned nil")
	}
	if ok := PQfireResultCreateEvents(conn, res); ok == 0 {
		t.Error("PQfireResultCreateEvents failed")
	}

	resData := CString("res-data")
	defer Free(unsafe.Pointer(resData))
	if ok := PQresultSetInstanceData(res, e.Proc(), unsafe.Pointer(resData)); ok == 0 {
		t.Error("PQresultSetInstanceData failed")
	}
	if got := PQresultInstanceData(res, e.Proc()); got != unsafe.Pointer(resData) {
		t.Errorf("PQresultInstanceData = %p, want %p", got, resData)
	}

	cp := PQcopyResult(res, PG_COPYRES_EVENTS)
	if cp == nil {
		t.Fatal("PQcopyResult returned nil")
	}

	// Finish the connection first. The results still carry the event proc.
	PQfinish(conn)
	PQclear(cp)
	PQclear(res)

	want := []event{
		{id: PGEVT_REGISTER, conn: conn},
		{id: PGEVT_RESULTCREATE, conn: conn, res: res},
		{id: PGEVT_RESULTCOPY, src: res, res: cp},
		{id: PGEVT_CONNDESTROY, conn: conn},
		{id: PGEVT_RESULTDESTROY, res: cp},
		{id: PGEVT_RESULTDESTROY, res: res},
	}
	// Compare with == only. The pointers are stale now and must not be
	// dereferenced (reflect.DeepEqual would follow unequal pointers).
	equal := len(events) == len(want)
	for i := 0; equal && i < len(want); i++ {
		equal = events[i] == want[i]
	}
	if !equal {
		t.Errorf("events =\n%+v\nwant\n%+v", events, want)
	}
}

func TestCallbackEventRegisterFailure(t *testing.T) {
	conn := callbackTestConn(t)

	var ids []PGEventId
	e := NewEventProc(func(id PGEventId, _ unsafe.Pointer) bool {
		ids = append(ids, id)
		return id != PGEVT_REGISTER // reject registration
	})
	name := CString("pggolib-reject")
	defer Free(unsafe.Pointer(name))

	if ok := PQregisterEventProc(conn, e.Proc(), name, e.Arg()); ok != 0 {
		t.Error("PQregisterEventProc succeeded although PGEVT_REGISTER failed")
	}
	// The registration was rolled back, so the conn no longer refers to e.
	PQfinish(conn)
	e.Release()

	if want := []PGEventId{PGEVT_REGISTER}; !reflect.DeepEqual(ids, want) {
		t.Errorf("events = %v, want %v", ids, want)
	}
}

func TestAdapterCopySharesLifetime(t *testing.T) {
	p := NewNoticeProcessor(func(string) {})
	other := *p
	p.Release()
	if other.Arg() != nil {
		t.Fatal("adapter copy retained a freed argument")
	}
	other.Release()
}

func TestFailedResultEvents(t *testing.T) {
	var reject PGEventId
	destroys := 0
	e := NewEventProc(func(id PGEventId, info unsafe.Pointer) bool {
		if id == PGEVT_RESULTDESTROY {
			destroys++
		}
		return id != reject
	})
	defer e.Release()
	c := callbackTestConn(t)
	defer PQfinish(c)
	name := CString("failed_events")
	defer Free(unsafe.Pointer(name))
	reject = PGEVT_RESULTCREATE
	if PQregisterEventProc(c, e.Proc(), name, e.Arg()) != 1 {
		t.Fatal("registration failed")
	}
	failed := PQmakeEmptyPGresult(c, PGRES_COMMAND_OK)
	if failed == nil {
		t.Fatal("no result")
	}
	if PQfireResultCreateEvents(c, failed) != 0 {
		t.Error("event failure not propagated")
	}
	PQclear(failed)
	if destroys != 0 {
		t.Fatal("destroy after failed initialization")
	}

	reject = PGEVT_RESULTCOPY
	src := PQmakeEmptyPGresult(c, PGRES_COMMAND_OK)
	if src == nil {
		t.Fatal("no source result")
	}
	if PQfireResultCreateEvents(c, src) == 0 {
		t.Error("source initialization failed")
	}
	dst := PQcopyResult(src, PG_COPYRES_EVENTS)
	if (dst != nil) != (PQlibVersion() >= 150000) {
		t.Error("unexpected copy failure behavior")
	}
	PQclear(dst)
	if destroys != 0 {
		t.Error("destroy after failed copy initialization")
	}
	PQclear(src)
	if destroys != 1 {
		t.Error("expected destroy event for source result")
	}
}
