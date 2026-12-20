package libpq

import "unsafe"

// PGnotify is owned by the caller of PQnotifies. Free it with PQfreeNotify.
type PGnotify struct {
	Relname *byte
	BePid   int32
	Extra   *byte
	next    *PGnotify
}

// PQconninfoOption is an entry in an array terminated by a nil Keyword.
// All strings belong to the array. Release its base with PQconninfoFree.
type PQconninfoOption struct {
	Keyword, Envvar, Compiled, Val, Label, Dispchar *byte
	Dispsize                                        int32
}

// PQprintOpt holds C stream formatting options for PQprint.
type PQprintOpt struct {
	Header, Align, Standard, HTML3, Expanded, Pager byte
	FieldSep, TableOpt, Caption                     *byte
	FieldName                                       **byte
}

// PGresAttDesc describes a column for PQsetResultAttrs.
type PGresAttDesc struct {
	Name              *byte
	Tableid           Oid
	Columnid, Format  int32
	Typid             Oid
	Typlen, Atttypmod int32
}

// PQArgBlock holds a fast-path argument for PQfn. Construct one with
// IntArg or BufferArg. The union is not a GC root.
type PQArgBlock struct {
	Len, IsInt int32
	u          uintptr
}

// IntArg constructs an integer fast-path argument.
func IntArg(value int32) PQArgBlock {
	a := PQArgBlock{Len: 4, IsInt: 1}
	*(*int32)(unsafe.Pointer(&a.u)) = value
	return a
}

// BufferArg references n bytes of C memory. Keep the allocation alive
// until PQfn returns. Do not pass a pointer to Go memory.
func BufferArg(p unsafe.Pointer, n int32) PQArgBlock {
	return PQArgBlock{Len: n, u: uintptr(p)}
}

// Event payloads are borrowed for the duration of a PGEventProc call.
type (
	PGEventRegister     struct{ Conn *PGconn }
	PGEventConnReset    struct{ Conn *PGconn }
	PGEventConnDestroy  struct{ Conn *PGconn }
	PGEventResultCreate struct {
		Conn   *PGconn
		Result *PGresult
	}
	PGEventResultCopy    struct{ Src, Dest *PGresult }
	PGEventResultDestroy struct{ Result *PGresult }
)

// PGpromptOAuthDevice is the payload of PQAUTHDATA_PROMPT_OAUTH_DEVICE.
type PGpromptOAuthDevice struct {
	VerificationURI, UserCode, VerificationURIComplete *byte
	ExpiresIn                                          int32
}

// PGoauthBearerRequest carries the OAuth request and C function pointers.
// Token and User must remain valid until the native cleanup callback.
type PGoauthBearerRequest struct {
	OpenIDConfiguration, Scope *byte
	Async, Cleanup             unsafe.Pointer
	Token                      *byte
	User                       unsafe.Pointer
}

// PGoauthBearerRequestV2 is the libpq 19 OAuth request extension.
type PGoauthBearerRequestV2 struct {
	V1            PGoauthBearerRequest
	Issuer, Error *byte
}
