#ifndef PGGOLIB_BINDING_H
#define PGGOLIB_BINDING_H
#include <stdlib.h>
#include <limits.h>
#include <libpq-fe.h>
#include <libpq-events.h>
#include <libpq/libpq-fs.h>
#include <pg_config.h>

#if PG_VERSION_NUM < 140000
#error "pggolib-c requires PostgreSQL libpq 14 or newer"
#endif
#if PG_VERSION_NUM < 170000
typedef struct pg_cancel_conn PGcancelConn;
typedef pg_int64 pg_usec_time_t;
#endif
#if PG_VERSION_NUM < 180000
typedef unsigned int PGauthData;
typedef int (*PQauthDataHook_type)(PGauthData, PGconn *, void *);
#endif
#endif
