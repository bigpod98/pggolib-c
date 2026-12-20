// Package libpq binds the system PostgreSQL client library via cgo.
//
// The raw API follows the public C headers, including ownership, buffer sizes,
// and return codes. It does not prevent use after free. Serialize operations
// on each PGconn. Never give libpq a Go pointer that it will retain.
// Use Connect, ExecParams and Value for common string and byte conversions.
package libpq

//go:generate go run ./internal/gen

/*
#cgo pkg-config: libpq
#include "binding.h"

static inline Oid go_atooid(const char *s) { return atooid(s); }
*/
import "C"

import (
	"strings"
	"unsafe"
)

const (
	HeaderVersion            = C.PG_VERSION_NUM
	InvalidOid           Oid = 0
	OID_MAX              Oid = ^Oid(0)
	PQnoPasswordSupplied     = C.PQnoPasswordSupplied
)

// The linked libpq version is constant for the lifetime of the process.
var loadedVersion = PQlibVersion()

// SupportsVersion reports whether both the headers and loaded client meet
// the given minimum libpq version (e.g. 170000 for 17). This is independent
// of the server version. The dynamic loader must first be able to start
// the program with the selected client library.
func SupportsVersion(minimum int32) bool {
	return HeaderVersion >= minimum && loadedVersion >= minimum
}

// Feature flags are Go booleans corresponding to the libpq header macros.
const (
	LIBPQ_HAS_PIPELINING            = HeaderVersion >= 140000
	LIBPQ_HAS_TRACE_FLAGS           = HeaderVersion >= 140000
	LIBPQ_HAS_SSL_LIBRARY_DETECTION = HeaderVersion >= 150000
	LIBPQ_HAS_ASYNC_CANCEL          = HeaderVersion >= 170000
	LIBPQ_HAS_CHANGE_PASSWORD       = HeaderVersion >= 170000
	LIBPQ_HAS_CHUNK_MODE            = HeaderVersion >= 170000
	LIBPQ_HAS_CLOSE_PREPARED        = HeaderVersion >= 170000
	LIBPQ_HAS_SEND_PIPELINE_SYNC    = HeaderVersion >= 170000
	LIBPQ_HAS_SOCKET_POLL           = HeaderVersion >= 170000
	LIBPQ_HAS_FULL_PROTOCOL_VERSION = HeaderVersion >= 180000
	LIBPQ_HAS_PROMPT_OAUTH_DEVICE   = HeaderVersion >= 180000
	LIBPQ_HAS_GET_THREAD_LOCK       = HeaderVersion >= 190000
	LIBPQ_HAS_OAUTH_BEARER_TOKEN_V2 = HeaderVersion >= 190000
)

// Opaque handles refer to native memory. Use the corresponding libpq
// destructor exactly once per owned handle.
type (
	PGconn       = C.PGconn
	PGcancel     = C.PGcancel
	PGcancelConn = C.PGcancelConn
	PGresult     = C.PGresult
	FILE         = C.FILE
	Oid          uint32
)

// Native function pointers must use the matching C calling convention.
// A Go function value is not a C function pointer.
type (
	PQnoticeReceiver              unsafe.Pointer
	PQnoticeProcessor             unsafe.Pointer
	Pgthreadlock_t                unsafe.Pointer
	PGEventProc                   unsafe.Pointer
	PQauthDataHook_type           unsafe.Pointer
	PQsslKeyPassHook_OpenSSL_type unsafe.Pointer
)

// CString makes a NUL-terminated C copy. Free it with Free.
// It panics on embedded NUL to prevent silent truncation.
func CString(s string) *byte {
	if strings.IndexByte(s, 0) >= 0 {
		panic("libpq: embedded NUL in C string")
	}
	return (*byte)(unsafe.Pointer(C.CString(s)))
}

// GoString copies a NUL-terminated string. A nil pointer yields "".
func GoString(p *byte) string { return C.GoString((*C.char)(unsafe.Pointer(p))) }

// Malloc allocates uninitialized C memory. Release it with Free.
func Malloc(n uintptr) unsafe.Pointer { return C.malloc(C.size_t(n)) }

// Free releases memory from CString or Malloc. For libpq allocations use
// PQfreemem or the object-specific destructor instead.
func Free(p unsafe.Pointer) { C.free(p) }

// PQsetdb implements the legacy connection macro.
func PQsetdb(host, port, options, tty, db *byte) *PGconn {
	return PQsetdbLogin(host, port, options, tty, db, nil, nil)
}

// PQfreeNotify implements the legacy notification release macro.
func PQfreeNotify(n *PGnotify) { PQfreemem(unsafe.Pointer(n)) }

// Atooid implements the atooid conversion macro.
func Atooid(s *byte) Oid { return Oid(C.go_atooid((*C.char)(unsafe.Pointer(s)))) }

// Fopen opens a native stream for PQtrace, PQprint or related calls.
// Call PQuntrace before closing a trace stream.
func Fopen(path, mode string) (*FILE, error) {
	p := CString(path)
	defer Free(unsafe.Pointer(p))
	m := CString(mode)
	defer Free(unsafe.Pointer(m))
	f, err := C.fopen((*C.char)(unsafe.Pointer(p)), (*C.char)(unsafe.Pointer(m)))
	if f == nil {
		return nil, err
	}
	return f, nil
}

// Fclose closes a stream created with Fopen.
func Fclose(f *FILE) error {
	if rc, err := C.fclose(f); rc != 0 {
		return err
	}
	return nil
}
