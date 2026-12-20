// C trampolines for the Go callback adapters in callbacks.go.
//
// Each function has the exact libpq callback signature (const-qualified where
// libpq says so), so libpq never calls through an incompatible function
// pointer type. Each one forwards to the matching exported Go function.

#include <libpq-fe.h>
#include <libpq-events.h>
#include "_cgo_export.h"

void
pggolib_cb_notice_receiver(void *arg, const PGresult *res)
{
	pggolibGoNoticeReceiver(arg, (PGresult *) res);
}

void
pggolib_cb_notice_processor(void *arg, const char *message)
{
	pggolibGoNoticeProcessor(arg, (char *) message);
}

int
pggolib_cb_event_proc(PGEventId evtId, void *evtInfo, void *passThrough)
{
	return pggolibGoEventProc(evtId, evtInfo, passThrough);
}
