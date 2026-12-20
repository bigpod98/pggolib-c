// Package abi exposes native layout information only to the binding tests.
package abi

/*
#cgo pkg-config: libpq
#include <libpq-events.h>
#include <pg_config.h>
#if PG_VERSION_NUM < 180000
typedef struct {} PGpromptOAuthDevice, PGoauthBearerRequest;
#endif
#if PG_VERSION_NUM < 190000
typedef struct {} PGoauthBearerRequestV2;
#endif
*/
import "C"

import (
	"unsafe"

	pq "git.tuxbase.com/bigpod/pggolib-c"
)

var layouts = [][2]any{
	{pq.PGnotify{}, C.PGnotify{}},
	{pq.PQconninfoOption{}, C.PQconninfoOption{}},
	{pq.PQprintOpt{}, C.PQprintOpt{}},
	{pq.PQArgBlock{}, C.PQArgBlock{}},
	{pq.PGresAttDesc{}, C.PGresAttDesc{}},
	{pq.PGEventRegister{}, C.PGEventRegister{}},
	{pq.PGEventConnReset{}, C.PGEventConnReset{}},
	{pq.PGEventConnDestroy{}, C.PGEventConnDestroy{}},
	{pq.PGEventResultCreate{}, C.PGEventResultCreate{}},
	{pq.PGEventResultCopy{}, C.PGEventResultCopy{}},
	{pq.PGEventResultDestroy{}, C.PGEventResultDestroy{}},
	{pq.PGpromptOAuthDevice{}, C.PGpromptOAuthDevice{}},
	{pq.PGoauthBearerRequest{}, C.PGoauthBearerRequest{}},
	{pq.PGoauthBearerRequestV2{}, C.PGoauthBearerRequestV2{}},
}

func integer(a pq.PQArgBlock) int32 {
	return int32(*(*C.int)(unsafe.Pointer(&(*C.PQArgBlock)(unsafe.Pointer(&a)).u)))
}
