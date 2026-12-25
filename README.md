# pggolib-c

Package `libpq` calls the system PostgreSQL client library through cgo.
It exposes all 194 functions declared in PostgreSQL 19's public
`libpq-fe.h` and `libpq-events.h`, including deprecated calls, plus the
connection and notification macros, public structs, enums, diagnostics and
large object flags. The module has no Go dependencies outside the standard
library. It does not register a `database/sql` driver.

## Installation

Use Go 1.21 or newer with cgo enabled, a C compiler, pkg-config, and matching
libpq development headers and shared library. On Debian or Ubuntu the build
packages are `build-essential pkg-config libpq-dev`. Check the selected
client with `pkg-config --modversion libpq`.

Builds support libpq 14 through 19. For the entire API, build and run with
libpq 19. The server may be a different version. The dynamic loader must find
a library providing the symbols used at build time. When switching between
libpq installations, rebuild with `go test -a ./...` to avoid stale cgo
objects.

Run this command in a project that already has a `go.mod`.

```sh
go get github.com/bigpod98/pggolib-c@latest
```

For an unpublished checkout, follow the
[local development instructions](#local-development) until the module
is available on GitHub.

## Run a query

This example uses libpq's usual connection defaults and environment variables
(`PGHOST`, `PGDATABASE`, `PGUSER`, `PGSSLMODE`, etc.). You can also pass a
PostgreSQL URI or keyword connection string to `Connect`.

```go
package main

import (
    "fmt"
    "log"

    pq "github.com/bigpod98/pggolib-c"
)

func main() {
    if err := run(); err != nil {
        log.Fatal(err)
    }
}

func run() error {
    c, err := pq.Connect("")
    if err != nil {
        return err
    }
    defer pq.PQfinish(c)

    params := []pq.Param{{Data: []byte("hello")}}
    res, err := pq.ExecParams(c, "SELECT $1::text", params, pq.FormatText)
    if err != nil {
        return err
    }
    defer pq.PQclear(res)
    if pq.PQresultStatus(res) != pq.PGRES_TUPLES_OK {
        return fmt.Errorf("query failed: %s", pq.GoString(pq.PQresultErrorMessage(res)))
    }
    value, err := pq.Value(res, 0, 0)
    if err != nil {
        return err
    }
    fmt.Println(string(value))
    return nil
}
```

`Exec`, `ExecParams` and `ExecPrepared` return a Go error if no result was
obtained. SQL errors are results. Check their status and inspect
`PQresultErrorField(res, PG_DIAG_SQLSTATE)` for a machine-readable code.
`SendQueryParams` and `SendQueryPrepared` copy their arguments during the
call. Drain asynchronous results with `PQgetResult` following libpq's
protocol for the selected mode.

A nil `Param.Data` sends SQL NULL. A non-nil empty slice sends an empty
value. Use `FormatBinary` with PostgreSQL's wire representation for binary
parameters. `Value` returns a Go copy, preserving embedded zero bytes and
the NULL vs empty distinction.

## Raw bindings

Use the [libpq manual](https://www.postgresql.org/docs/19/libpq.html)
for argument meanings, valid call sequences, buffer sizes and return codes.
The generated Go doc includes each C prototype. Names match C with the first
letter capitalized where needed, e.g. `Lo_open` and `Pg_char_to_encoding`.
Internal implementation symbols such as PQExpBuffer are outside the public
client API.

| C type | Go representation |
| --- | --- |
| `int`, `int *` | `int32`, `*int32` |
| `Oid`, `size_t`, `int64_t` | `Oid` (uint32), `uintptr`, `int64` |
| `char *`, `unsigned char *`, `char **` | `*byte`, `*byte`, `**byte` |
| `void *`, native function pointers | `unsafe.Pointer`, named pointer types |
| `PGconn *`, `PGresult *`, `FILE *` | `*PGconn`, `*PGresult`, `*FILE` |

`HeaderVersion` is the build-time PG_VERSION_NUM. `PQlibVersion()` reports
the loaded client. Use `SupportsVersion(170000)`, for example, to check that
both support a libpq 17 call. The boolean `LIBPQ_HAS_*` constants describe
the headers only. Version-gated calls panic before entering C if either
version is too old. This check can only run once the program starts. A
loader that resolves symbols eagerly can reject an older shared library
before Go initialization. Deploy a client at least as new as the headers.

| Minimum client | Additions available through the binding |
| --- | --- |
| 14 | Pipeline mode, trace flags, all earlier calls |
| 15 | SSL library detection without a connection |
| 16 | `PQconnectionUsedGSSAPI` |
| 17 | Async cancellation, chunked rows, close prepared/portal, password change, socket polling and send pipeline sync |
| 18 | Full protocol version and OAuth hooks |
| 19 | Thread lock getter and OAuth bearer request V2 |

### Ownership

The raw API is unsafe. Supply valid pointers, lengths and indices. Treat
borrowed or const data as read-only. Serialize access to each connection,
check `PQisthreadsafe` on older builds, and coordinate process-global hooks.
A raw `PQconnectdb` can return a non-nil failed connection. Check `PQstatus`
and finish it even on failure. There are no finalizers.

| Owned resource | Release |
| --- | --- |
| Connection or result, including error results | `PQfinish` or `PQclear` |
| Cancel handle | `PQfreeCancel` for `PGcancel`, `PQcancelFinish` for `PGcancelConn` |
| Option array | `PQconninfoFree` on its first element |
| Allocated escapes, password strings, verbose diagnostics, parse error strings, notifications, COPY output | `PQfreemem(unsafe.Pointer(p))` |
| `CString` or `Malloc` | `Free(unsafe.Pointer(p))` |
| Stream from `Fopen` | `Fclose` after `PQuntrace` if tracing |

`PQgetvalue`, `PQfname`, `PQresultErrorField` and `PQresultAlloc` point into
a result and expire on `PQclear`. Copy connection messages before another
operation changes them. `GoString` copies NUL-terminated text. `CString`
panics on embedded NUL. For binary values use `Value` or an explicit length.
For `PQfn` use `IntArg` and `BufferArg` and provide an adequately sized output
buffer for the selected function.

Never store unpinned Go pointers in C. Use native allocations for retained
data. Even during a single call, arrays passed as `**byte` must contain
only nil, C pointers or pointers to explicitly pinned, pointer-free Go
storage. Use `CString` for text entries or the parameter helpers above.

### Callbacks

Keep callbacks alive through the destruction of every connection,
result and result copy that carries them. In particular, results may outlive
their connection. To install a formatted notice handler, arrange cleanup in
reverse order as below.

```go
handler := pq.NewNoticeProcessor(func(message string) { log.Print(message) })
defer handler.Release()
c, err := pq.Connect("")
if err != nil {
    return err
}
defer pq.PQfinish(c)
pq.PQsetNoticeProcessor(c, handler.Proc(), handler.Arg())
// Clear all results before handler.Release runs.
```

`NewNoticeReceiver` receives a borrowed result. `NewEventProc` receives
a typed event ID and a borrowed payload. Clean up per-result resources
before reporting failed initialization, since the destroy event is then
suppressed. See `EventProcFunc` for the different failure behavior in
libpq 14 and 15+. The event adapter shares one C
function pointer, so register at most one Go event adapter per connection.
Keep callbacks short, avoid reentering the connection, and never let a panic
escape into C. For native hooks such as SSL key passwords, OAuth and thread
locks, supply a C function pointer with the signature in the headers. A Go
function value cannot be cast to a C function pointer.

## Local development

To try a local checkout from another Go module, replace the path below
with the absolute path to this repository. Run these commands in the
consuming module.

```sh
go mod edit -replace github.com/bigpod98/pggolib-c=/absolute/path/to/pggolib-c
GOPROXY=off go get github.com/bigpod98/pggolib-c
```

Remove the local override with
`go mod edit -dropreplace github.com/bigpod98/pggolib-c` before fetching a
published version.

## Verification

The [CI workflow](.github/workflows/ci.yml) tests libpq 14 through 19
against a PostgreSQL 15 server on Linux/amd64. All six client versions
passed with Go 1.25.13 and 1.27.5. Go 1.21.13 was tested with clients 14
and 19. This coverage does not extend to other server versions, operating
systems or architectures.

Run the following checks from the repository root.

```sh
go test ./...
go vet ./...
GOEXPERIMENT=cgocheck2 go test ./...
go test -race ./...
```

Set `LIBPQ_TEST_DSN` to a disposable PostgreSQL database to include live
tests. They use multiple connections, temporary tables, notifications,
large objects in a rolled-back transaction, and cancellation of a test query.
Use a role with those privileges. Tests without this variable run offline.
Set `LIBPQ_TEST_MAJOR` to an expected client major (for example, `19`) to
check both the headers and loaded library in `TestVersions`.

`TestPublicAPI` compares the installed header declarations with native calls
in the checked-in wrappers. The ABI tests check Go field sizes and offsets
against cgo. To regenerate `api.go`, select libpq 19 headers with pkg-config
and run `go generate ./...`. Review version guards for any new declarations.

## License

The original pggolib-c code, tests and documentation are licensed under
the [MIT License](LICENSE).

The API declarations derived from PostgreSQL headers remain subject to the
[PostgreSQL License](POSTGRESQL-COPYRIGHT). Include both license files when
redistributing the source.
