package libpq_test

import (
	"os"
	"testing"
	"time"
	"unsafe"

	pq "git.tuxbase.com/bigpod/pggolib-c"
)

// These process-wide hooks are exercised serially with their default settings.
func TestHooks(t *testing.T) {
	pq.PQinitSSL(1)
	pq.PQinitOpenSSL(1, 1)
	if pq.PQisthreadsafe() == 0 && pq.SupportsVersion(170000) {
		t.Error("expected thread-safe libpq")
	}
	old := pq.PQregisterThreadLock(nil)
	pq.PQregisterThreadLock(old)
	hook := pq.PQgetSSLKeyPassHook_OpenSSL()
	pq.PQsetSSLKeyPassHook_OpenSSL(hook)
	var buf [8]byte
	if n := pq.PQdefaultSSLKeyPassHook_OpenSSL(&buf[0], 8, nil); n > 0 {
		t.Error("unexpected passphrase")
	}
	if pq.SupportsVersion(180000) {
		auth := pq.PQgetAuthDataHook()
		pq.PQsetAuthDataHook(auth)
		if pq.PQdefaultAuthDataHook(pq.PQAUTHDATA_PROMPT_OAUTH_DEVICE, nil, unsafe.Pointer(&pq.PGpromptOAuthDevice{})) != 0 {
			t.Error("unexpected OAuth handling")
		}
	}
}

func TestOfflineCredentials(t *testing.T) {
	// An invalid connection prevents any password change from reaching a server.
	c := pq.PQconnectStart(liveString(t, "invalid_libpq_key=test"))
	if c == nil {
		t.Fatal("no connection handle")
	}
	defer pq.PQfinish(c)
	if pq.PQstatus(c) != pq.CONNECTION_BAD {
		t.Fatal("expected invalid connection")
	}
	password, user := liveString(t, "sample"), liveString(t, "sample_user")
	hash := pq.PQencryptPassword(password, user)
	defer pq.PQfreemem(unsafe.Pointer(hash))
	if hash != nil && pq.GoString(hash) == "" {
		t.Error("empty password hash")
	}
	scram := pq.PQencryptPasswordConn(c, password, user, liveString(t, "scram-sha-256"))
	defer pq.PQfreemem(unsafe.Pointer(scram))
	if scram == nil || pq.GoString(scram) == "" {
		t.Error("no SCRAM password")
	}
	if pq.SupportsVersion(170000) {
		if r := pq.PQchangePassword(c, user, password); r != nil {
			defer pq.PQclear(r)
			if pq.PQresultStatus(r) != pq.PGRES_FATAL_ERROR {
				t.Fatal("password change on bad connection succeeded")
			}
		}
	}
	// The legacy form treats an invalid port as an immediate connection error.
	legacy := pq.PQsetdb(liveString(t, "127.0.0.1"), liveString(t, "invalid"), nil, nil, liveString(t, "sample"))
	if legacy == nil {
		t.Fatal("no legacy connection handle")
	}
	defer pq.PQfinish(legacy)
	if pq.PQstatus(legacy) != pq.CONNECTION_BAD {
		t.Error("accepted invalid port")
	}
}

func TestLegacyEscapes(t *testing.T) {
	t.Setenv("PGCLIENTENCODING", "UTF8")
	if pq.PQenv2encoding() != pq.Pg_char_to_encoding(liveString(t, "UTF8")) {
		t.Error("client encoding mismatch")
	}
	var buf [7]byte
	n := pq.PQescapeString(&buf[0], liveString(t, "a'b"), 3)
	if string(buf[:n]) != "a''b" {
		t.Error("incorrect quote escaping")
	}
	escaped := pq.PQescapeBytea(liveString(t, "abc"), 3, &n)
	defer pq.PQfreemem(unsafe.Pointer(escaped))
	if n != 4 || pq.GoString(escaped) != "abc" {
		t.Error("incorrect bytea escaping")
	}
}

func TestLiveConnectionLifecycle(t *testing.T) {
	dsn := os.Getenv("LIBPQ_TEST_DSN")
	if dsn == "" {
		t.Skip("set LIBPQ_TEST_DSN")
	}
	keys := [...]*byte{liveString(t, "dbname"), liveString(t, "connect_timeout"), nil}
	values := [...]*byte{liveString(t, dsn), liveString(t, "5"), nil}
	if pq.PQpingParams(&keys[0], &values[0], 1) != pq.PQPING_OK {
		t.Fatal("ping failed")
	}
	c := pq.PQconnectStartParams(&keys[0], &values[0], 1)
	if c == nil {
		t.Fatal("no connection handle")
	}
	resets := 0
	event := pq.NewEventProc(func(id pq.PGEventId, info unsafe.Pointer) bool {
		if id == pq.PGEVT_CONNRESET && (*pq.PGEventConnReset)(info).Conn == c {
			resets++
		}
		return true
	})
	defer event.Release()
	defer pq.PQfinish(c)
	poll := func(fn func(*pq.PGconn) pq.PostgresPollingStatusType) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			status := fn(c)
			if status == pq.PGRES_POLLING_OK {
				return
			}
			if status == pq.PGRES_POLLING_FAILED || time.Now().After(deadline) {
				t.Fatalf("connection poll failed: %s", pq.GoString(pq.PQerrorMessage(c)))
			}
			time.Sleep(time.Millisecond)
		}
	}
	poll(pq.PQconnectPoll)
	if pq.PQregisterEventProc(c, event.Proc(), liveString(t, "reset"), event.Arg()) != 1 {
		t.Fatal("missing event registration")
	}
	if pq.PQresetStart(c) != 1 {
		t.Fatal("reset failed")
	}
	poll(pq.PQresetPoll)
	pq.PQreset(c)
	if resets != 2 || pq.PQstatus(c) != pq.CONNECTION_OK || pq.PQtransactionStatus(c) != pq.PQTRANS_IDLE {
		t.Fatal("unexpected state after resets")
	}
	opts := pq.PQconninfo(c)
	if opts == nil {
		t.Fatal("missing connection options")
	}
	pq.PQconninfoFree(opts)
	if pq.PQsocket(c) < 0 || pq.PQserverVersion(c) <= 0 || pq.PQprotocolVersion(c) != 3 {
		t.Fatal("bad protocol metadata")
	}
	if pq.SupportsVersion(180000) && pq.PQfullProtocolVersion(c)/10000 != 3 {
		t.Fatal("unexpected protocol major")
	}
	if pq.PQdb(c) == nil || pq.PQuser(c) == nil || pq.PQport(c) == nil || pq.PQhost(c) == nil {
		t.Fatal("missing connection settings")
	}
	// Optional attributes vary with transport, authentication and build.
	_ = pq.PQhostaddr(c)
	_ = pq.PQtty(c)
	_ = pq.PQoptions(c)
	_ = pq.PQpass(c)
	if pq.PQconnectionNeedsPassword(c) != 0 {
		t.Fatal("connected but still needs password")
	}
	_ = pq.PQconnectionUsedPassword(c)
	if pq.SupportsVersion(160000) {
		_ = pq.PQconnectionUsedGSSAPI(c)
	}
	if pq.PQsslInUse(c) == 0 {
		if pq.PQgetssl(c) != nil || pq.PQsslStruct(c, liveString(t, "OpenSSL")) != nil {
			t.Error("unexpected TLS session")
		}
	}
	_ = pq.PQsslAttributeNames(c)
	_ = pq.PQsslAttribute(c, liveString(t, "protocol"))
	if pq.PQgssEncInUse(c) != 0 && pq.PQgetgssctx(c) == nil {
		t.Error("missing GSS context")
	}
	if pq.PQgssEncInUse(c) == 0 {
		_ = pq.PQgetgssctx(c)
	}
	name := pq.PQparameterStatus(c, liveString(t, "client_encoding"))
	if name == nil || pq.PQclientEncoding(c) != pq.Pg_char_to_encoding(name) {
		t.Fatal("client encoding mismatch")
	}
	// Copy the borrowed name before the next command invalidates it.
	if pq.PQsetClientEncoding(c, liveString(t, pq.GoString(name))) != 0 {
		t.Fatal("encoding round trip failed")
	}
}

func TestLiveIdleCancel(t *testing.T) {
	db := liveConnect(t)
	c := db.conn
	cancel := pq.PQgetCancel(c)
	db.check(cancel != nil, "PQgetCancel")
	defer pq.PQfreeCancel(cancel)
	var buf [512]byte
	if pq.PQcancel(cancel, &buf[0], int32(len(buf))) != 1 {
		t.Fatal(pq.GoString(&buf[0]))
	}
	db.check(pq.PQrequestCancel(c) == 1, "PQrequestCancel")
	if pq.SupportsVersion(170000) {
		cc := pq.PQcancelCreate(c)
		db.check(cc != nil, "PQcancelCreate")
		defer pq.PQcancelFinish(cc)
		ok := pq.PQcancelBlocking(cc)
		msg := pq.GoString(pq.PQcancelErrorMessage(cc))
		if ok != 1 {
			t.Fatal(msg)
		}
	}
}
