package libpq

// Optional Go adapters for the three libpq callback kinds:
//
//	PQnoticeReceiver  -> NoticeReceiver  (for PQsetNoticeReceiver)
//	PQnoticeProcessor -> NoticeProcessor (for PQsetNoticeProcessor)
//	PGEventProc       -> EventProc       (for PQregisterEventProc)
//
// Each kind has exactly one C trampoline (callbacks.c), shared by every adapter
// of that kind. The trampoline is what Proc returns. What tells adapters apart
// is the opaque argument returned by Arg (libpq's "arg" / "passThrough"). Arg
// is a block of C memory that holds a runtime/cgo.Handle referring to the
// adapter. No integer is ever converted to a pointer. The handle stays in C
// memory, and the trampoline reads it back through the pointer.

/*
#include <stdlib.h>
#include <libpq-fe.h>
#include <libpq-events.h>

// Defined in callbacks.c. They have the exact libpq callback signatures and
// forward to the exported Go functions below.
extern void pggolib_cb_notice_receiver(void *arg, const PGresult *res);
extern void pggolib_cb_notice_processor(void *arg, const char *message);
extern int pggolib_cb_event_proc(PGEventId evtId, void *evtInfo, void *passThrough);
*/
import "C"

import (
	"runtime/cgo"
	"sync"
	"unsafe"
)

// NoticeReceiverFunc handles one notice or warning for a [NoticeReceiver]. res
// has status PGRES_NONFATAL_ERROR and belongs to libpq. Read it
// (PQresultErrorMessage, PQresultErrorField, ...) during the call, and do not
// PQclear it or keep it after returning.
//
// The function runs on the goroutine whose libpq call produced the notice. It
// may run concurrently if the adapter is installed on several connections that
// are used from different goroutines. It must not panic. A panic would unwind
// through libpq's C frames and leave libpq in an inconsistent state.
type NoticeReceiverFunc func(res *PGresult)

// NoticeProcessorFunc handles one formatted notice or warning message for a
// [NoticeProcessor]. The message usually ends with a newline. It is copied into
// a Go string before the call. The concurrency and no-panic rules of
// [NoticeReceiverFunc] apply.
type NoticeProcessorFunc func(message string)

// EventProcFunc handles one libpq event for an [EventProc]. evtInfo points to
// the C struct for evtID and is only valid during the call:
//
//	PGEVT_REGISTER      *PGEventRegister
//	PGEVT_CONNRESET     *PGEventConnReset
//	PGEVT_CONNDESTROY   *PGEventConnDestroy
//	PGEVT_RESULTCREATE  *PGEventResultCreate
//	PGEVT_RESULTCOPY    *PGEventResultCopy
//	PGEVT_RESULTDESTROY *PGEventResultDestroy
//
// Return true for success. Returning false on PGEVT_REGISTER rejects
// registration. Destroy events ignore the return value.
//
// If result creation or copying fails, clean up any resources for that
// result before returning false. The handler will not receive a destroy
// event for a result it failed to initialize. PQfireResultCreateEvents
// reports failure even when libpq otherwise preserves the result.
//
// On libpq 14 a false return on reset marks the connection bad, a failed
// automatic result-create event makes the query result fatal, and a failed
// copy event makes PQcopyResult return nil. From libpq 15, reset ignores
// the return value and failed result events leave the result usable.
// Instance data can be accessed with functions such as PQinstanceData.
// The concurrency and no-panic rules of [NoticeReceiverFunc] apply.
type EventProcFunc func(evtID PGEventId, evtInfo unsafe.Pointer) bool

// NoticeReceiver adapts a [NoticeReceiverFunc] for PQsetNoticeReceiver:
//
//	r := NewNoticeReceiver(fn)
//	prev := PQsetNoticeReceiver(conn, r.Proc(), r.Arg())
//	...
//	PQfinish(conn) // and PQclear every result that captured r
//	r.Release()
//
// libpq copies the (Proc, Arg) pair into the PGconn, into every PGresult
// created from that connection while r is installed, and into PQcopyResult
// copies made with PG_COPYRES_NOTICEHOOKS. Installing another receiver on the
// connection does not detach r from results that already exist. Release must
// wait until all of those objects are destroyed. See [NoticeReceiver.Release].
type NoticeReceiver struct {
	cell *callbackCell
	fn   NoticeReceiverFunc
}

// NewNoticeReceiver returns an adapter that calls fn. It panics if fn is nil.
// The adapter and fn stay alive until Release is called, even if nothing in Go
// refers to the adapter any more.
func NewNoticeReceiver(fn NoticeReceiverFunc) *NoticeReceiver {
	if fn == nil {
		panic("libpq: NewNoticeReceiver called with nil function")
	}
	r := &NoticeReceiver{fn: fn}
	r.cell = newCallbackCell(r)
	return r
}

// Proc returns the shared notice receiver trampoline. It is the same value
// for every NoticeReceiver, and it may be called on a nil receiver.
func (*NoticeReceiver) Proc() PQnoticeReceiver {
	return PQnoticeReceiver(unsafe.Pointer(C.pggolib_cb_notice_receiver))
}

// Arg returns the arg to pass together with Proc, or nil after Release. The
// trampoline does nothing when it is called with a nil arg.
func (r *NoticeReceiver) Arg() unsafe.Pointer { return r.cell.pointer() }

// Release deletes the handle and frees the C memory behind Arg.
//
// Call it only after every object that may refer to Arg has been destroyed:
// every PGconn the receiver was installed on (PQfinish), every PGresult that
// captured it (PQclear), and every copy. Releasing earlier leaves libpq with a
// dangling pointer, and the next notice through it is a use-after-free
// (undefined behaviour).
//
// Release is idempotent and safe for concurrent use. It may be called from
// inside fn if no later callback can reach the adapter. The trampoline does
// not touch Arg after fn returns.
func (r *NoticeReceiver) Release() { r.cell.release() }

// NoticeProcessor adapts a [NoticeProcessorFunc] for PQsetNoticeProcessor:
//
//	p := NewNoticeProcessor(fn)
//	prev := PQsetNoticeProcessor(conn, p.Proc(), p.Arg())
//	...
//	PQfinish(conn) // and PQclear every result that captured p
//	p.Release()
//
// libpq's default notice receiver calls the processor. If a custom notice
// receiver is installed, the processor runs only if that receiver calls it.
// libpq copies the pair into the same objects as for [NoticeReceiver], and the
// same Release rules apply.
type NoticeProcessor struct {
	cell *callbackCell
	fn   NoticeProcessorFunc
}

// NewNoticeProcessor returns an adapter that calls fn. It panics if fn is nil.
// The adapter and fn stay alive until Release is called.
func NewNoticeProcessor(fn NoticeProcessorFunc) *NoticeProcessor {
	if fn == nil {
		panic("libpq: NewNoticeProcessor called with nil function")
	}
	p := &NoticeProcessor{fn: fn}
	p.cell = newCallbackCell(p)
	return p
}

// Proc returns the shared notice processor trampoline. It is the same value
// for every NoticeProcessor, and it may be called on a nil receiver.
func (*NoticeProcessor) Proc() PQnoticeProcessor {
	return PQnoticeProcessor(unsafe.Pointer(C.pggolib_cb_notice_processor))
}

// Arg returns the arg to pass together with Proc, or nil after Release. The
// trampoline does nothing when it is called with a nil arg.
func (p *NoticeProcessor) Arg() unsafe.Pointer { return p.cell.pointer() }

// Release deletes the handle and frees the C memory behind Arg. The rules of
// [NoticeReceiver.Release] apply: call it only after every PGconn, PGresult
// and copy that may refer to Arg has been destroyed.
func (p *NoticeProcessor) Release() { p.cell.release() }

// EventProc adapts an [EventProcFunc] for PQregisterEventProc:
//
//	e := NewEventProc(fn)
//	name := CString("myext")
//	ok := PQregisterEventProc(conn, e.Proc(), name, e.Arg())
//	Free(unsafe.Pointer(name)) // libpq copies the name
//	...
//	PQfinish(conn) // and PQclear every result and copy carrying the event
//	e.Release()
//
// # Uniqueness
//
// libpq identifies an event proc by its function pointer. All EventProc
// adapters share one trampoline, so they all have the same Proc value. As a
// result:
//
//   - At most one EventProc can be registered on a given PGconn. A second
//     PQregisterEventProc with any EventProc on the same connection returns 0,
//     and the second adapter is not called, not even for PGEVT_REGISTER.
//     Dispatch to several Go handlers from one EventProcFunc if needed.
//   - PQsetInstanceData, PQinstanceData, PQresultSetInstanceData and
//     PQresultInstanceData with Proc() refer to whichever EventProc is
//     registered on that connection or result.
//
// Registering the same EventProc on many connections is allowed.
//
// # Lifetime
//
// libpq copies the (Proc, Arg) pair into the PGconn, into every PGresult
// created from that connection, and into PQcopyResult copies made with
// PG_COPYRES_EVENTS. libpq cannot unregister an event proc, so the connection
// refers to the adapter until PQfinish and each result until PQclear. A result
// may outlive its connection. If fn returns false for PGEVT_REGISTER, the
// registration is rolled back and that connection does not refer to the
// adapter. See [EventProc.Release].
type EventProc struct {
	cell *callbackCell
	fn   EventProcFunc
}

// NewEventProc returns an adapter that calls fn. It panics if fn is nil. The
// adapter and fn stay alive until Release is called.
func NewEventProc(fn EventProcFunc) *EventProc {
	if fn == nil {
		panic("libpq: NewEventProc called with nil function")
	}
	e := &EventProc{fn: fn}
	e.cell = newCallbackCell(e)
	return e
}

// Proc returns the shared event proc trampoline. It is the same value for
// every EventProc, and it may be called on a nil receiver. Use it as the proc
// argument to PQregisterEventProc and to the instance-data functions.
func (*EventProc) Proc() PGEventProc {
	return PGEventProc(unsafe.Pointer(C.pggolib_cb_event_proc))
}

// Arg returns the passThrough to pass together with Proc, or nil after
// Release. The trampoline returns 0 (failure) when it is called with a nil
// passThrough, so registering with a nil Arg fails.
func (e *EventProc) Arg() unsafe.Pointer { return e.cell.pointer() }

// Release deletes the handle and frees the C memory behind Arg.
//
// Call it only after every PGconn the adapter is registered on has been
// finished and every PGresult and copy carrying it has been cleared. libpq
// calls the adapter from inside PQfinish (PGEVT_CONNDESTROY) and PQclear
// (PGEVT_RESULTDESTROY), so Release must come after those calls return.
// Releasing earlier is a use-after-free (undefined behaviour).
//
// Release is idempotent and safe for concurrent use. It may be called from
// inside fn if no later callback can reach the adapter. The trampoline does
// not touch Arg after fn returns.
func (e *EventProc) Release() { e.cell.release() }

// callbackCell owns the C memory that holds an adapter's cgo.Handle. Its
// address is the arg/passThrough given to libpq.
type callbackCell struct {
	mu  sync.Mutex
	arg unsafe.Pointer // C memory holding a cgo.Handle; nil after release
}

func newCallbackCell(v any) *callbackCell {
	p := C.malloc(C.size_t(unsafe.Sizeof(cgo.Handle(0))))
	*(*cgo.Handle)(p) = cgo.NewHandle(v)
	return &callbackCell{arg: p}
}

func (c *callbackCell) pointer() unsafe.Pointer {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.arg
}

func (c *callbackCell) release() {
	if c == nil {
		return
	}
	c.mu.Lock()
	p := c.arg
	c.arg = nil
	c.mu.Unlock()
	if p == nil {
		return
	}
	h := (*cgo.Handle)(p)
	h.Delete()
	*h = 0
	C.free(p)
}

// callbackLookup returns the adapter whose cell is arg, or nil.
func callbackLookup(arg unsafe.Pointer) any {
	if arg == nil {
		return nil
	}
	h := *(*cgo.Handle)(arg)
	if h == 0 {
		return nil
	}
	return h.Value()
}

//export pggolibGoNoticeReceiver
func pggolibGoNoticeReceiver(arg unsafe.Pointer, res *C.PGresult) {
	if r, ok := callbackLookup(arg).(*NoticeReceiver); ok {
		r.fn((*PGresult)(res))
	}
}

//export pggolibGoNoticeProcessor
func pggolibGoNoticeProcessor(arg unsafe.Pointer, message *C.char) {
	if p, ok := callbackLookup(arg).(*NoticeProcessor); ok {
		var s string
		if message != nil {
			s = C.GoString(message)
		}
		p.fn(s)
	}
}

//export pggolibGoEventProc
func pggolibGoEventProc(evtID C.PGEventId, evtInfo, passThrough unsafe.Pointer) C.int {
	if e, ok := callbackLookup(passThrough).(*EventProc); ok && e.fn(PGEventId(evtID), evtInfo) {
		return 1
	}
	return 0
}
