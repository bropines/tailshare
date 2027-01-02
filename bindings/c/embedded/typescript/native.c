// Node-API 8. Link to the embedded engine. No native handle crosses into JS.
#define NAPI_VERSION 8
#include <node_api.h>
#include <stdlib.h>
#include "../reply_slot.h"

static const napi_type_tag engine_tag = { UINT64_C(0x5368617265545341), UINT64_C(0xbf0cc321ea5ce441) };

static napi_value failure(napi_env env, int code) {
    const char *names[] = {"abi","invalid","closed","init","busy"};
    napi_throw_error(env, NULL, code >= 1 && code <= 4 ? names[code] : "abi");
    return NULL;
}

static void release(napi_env env, void *data, void *hint) {
    (void)env;
    (void)hint;
    uint64_t *id = data;
    if (*id) ts_engine_close(*id);
    free(id);
}

static uint64_t *unwrap(napi_env env, napi_value self) {
    bool valid = false;
    void *ptr = NULL;
    if (napi_check_object_type_tag(env, self, &engine_tag, &valid) != napi_ok || !valid ||
        napi_unwrap(env, self, &ptr) != napi_ok) return NULL;
    return ptr;
}

static char *read_input(napi_env env, napi_value arg, size_t *n) {
    if (napi_get_value_string_utf8(env, arg, NULL, 0, n) != napi_ok ||
        *n == 0 || *n > TS_ENGINE_REQUEST_LIMIT) return NULL;
    char *buf = malloc(*n + 1);
    size_t read = 0;
    if (!buf || napi_get_value_string_utf8(env, arg, buf, *n + 1, &read) != napi_ok ||
        read != *n) {
        free(buf);
        return NULL;
    }
    return buf;
}

static napi_value do_call(napi_env env, napi_callback_info info) {
    napi_value arg, self, result;
    size_t argc = 1, n;
    if (napi_get_cb_info(env, info, &argc, &arg, &self, NULL) != napi_ok || argc != 1)
        return failure(env, TS_ENGINE_INVALID);
    uint64_t *id = unwrap(env, self);
    if (!id || !*id) return failure(env, TS_ENGINE_CLOSED);
    char *request = read_input(env, arg, &n);
    if (!request) return failure(env, TS_ENGINE_INVALID);
    char *reply = ts_reply_take();
    int rc = reply ? ts_engine_call(*id, request, n, reply, TS_ENGINE_REPLY_CAPACITY) : TS_ENGINE_BUSY;
    free(request);
    size_t used = rc ? 0 : ts_reply_length(reply);
    if (used == TS_ENGINE_REPLY_CAPACITY) rc = TS_ENGINE_INVALID;
    if (!rc && napi_create_string_utf8(env, reply, used, &result) != napi_ok)
        rc = TS_ENGINE_BUSY;
    ts_reply_put(reply);
    if (rc) return failure(env, rc);
    return result;
}

// A worker only holds a numeric ABI handle and its own buffers. Keeping the
// wrapper alive prevents GC-driven close. Explicit close cancels pending calls.
struct pending {
    napi_async_work work;
    napi_deferred promise;
    napi_ref owner;
    uint64_t id;
    char *request;
    size_t length;
    char *reply;
    int status;
};

static void cleanup(napi_env env, struct pending *p) {
    if (p->owner) napi_delete_reference(env, p->owner);
    if (p->work) napi_delete_async_work(env, p->work);
    free(p->request);
    ts_reply_put(p->reply);
    free(p);
}

static void execute(napi_env env, void *data) {
    (void)env;
    struct pending *p = data;
    p->reply = ts_reply_take();
    p->status = p->reply ? ts_engine_call(p->id, p->request, p->length, p->reply,
                                            TS_ENGINE_REPLY_CAPACITY) : TS_ENGINE_BUSY;
}

static void complete(napi_env env, napi_status status, void *data) {
    struct pending *p = data;
    napi_value value;
    size_t used = p->reply ? ts_reply_length(p->reply) : 0;
    if (used == TS_ENGINE_REPLY_CAPACITY) p->status = TS_ENGINE_INVALID;
    if (status == napi_ok && p->status == TS_ENGINE_OK &&
        napi_create_string_utf8(env, p->reply, used, &value) == napi_ok) {
        napi_resolve_deferred(env, p->promise, value);
    } else {
        napi_value message;
        const char *code = p->status == TS_ENGINE_CLOSED ? "closed" :
                           p->status == TS_ENGINE_INVALID ? "invalid" : "busy";
        if (napi_create_string_utf8(env, code, NAPI_AUTO_LENGTH, &message) == napi_ok &&
            napi_create_error(env, NULL, message, &value) == napi_ok) {
            napi_reject_deferred(env, p->promise, value);
        }
    }
    cleanup(env, p);
}

static napi_value do_async(napi_env env, napi_callback_info info) {
    napi_value arg, self, promise, name;
    size_t argc = 1;
    if (napi_get_cb_info(env, info, &argc, &arg, &self, NULL) != napi_ok || argc != 1)
        return failure(env, TS_ENGINE_INVALID);
    uint64_t *id = unwrap(env, self);
    if (!id || !*id) return failure(env, TS_ENGINE_CLOSED);
    struct pending *p = calloc(1, sizeof(*p));
    if (!p) return failure(env, TS_ENGINE_BUSY);
    p->id = *id;
    p->request = read_input(env, arg, &p->length);
    if (!p->request) {
        cleanup(env, p);
        return failure(env, TS_ENGINE_INVALID);
    }
    if (napi_create_reference(env, self, 1, &p->owner) != napi_ok ||
        napi_create_string_utf8(env, "TailShare", NAPI_AUTO_LENGTH, &name) != napi_ok ||
        napi_create_promise(env, &p->promise, &promise) != napi_ok ||
        napi_create_async_work(env, NULL, name, execute, complete, p, &p->work) != napi_ok ||
        napi_queue_async_work(env, p->work) != napi_ok) {
        cleanup(env, p);
        return failure(env, TS_ENGINE_BUSY);
    }
    return promise;
}

static napi_value do_close(napi_env env, napi_callback_info info) {
    napi_value self;
    if (napi_get_cb_info(env, info, NULL, NULL, &self, NULL) != napi_ok)
        return failure(env, TS_ENGINE_INVALID);
    uint64_t *id = unwrap(env, self);
    if (!id) return failure(env, TS_ENGINE_INVALID);
    int rc = *id ? ts_engine_close(*id) : TS_ENGINE_OK;
    *id = 0;
    if (rc) return failure(env, rc);
    return NULL;
}

static napi_value do_open(napi_env env, napi_callback_info info) {
    napi_value arg, obj;
    size_t argc = 1, n;
    if (ts_engine_version() != TS_ENGINE_ABI_VERSION ||
        napi_get_cb_info(env, info, &argc, &arg, NULL, NULL) != napi_ok || argc != 1)
        return failure(env, TS_ENGINE_INVALID);
    char *config = read_input(env, arg, &n);
    if (!config) return failure(env, TS_ENGINE_INVALID);
    uint64_t *id = calloc(1, sizeof(*id));
    int rc = id ? ts_engine_open(config, n, id) : TS_ENGINE_BUSY;
    free(config);
    if (rc) {
        free(id);
        return failure(env, rc);
    }
    napi_property_descriptor methods[] = {
        { "call", NULL, do_call, NULL, NULL, NULL, napi_default, NULL },
        { "callAsync", NULL, do_async, NULL, NULL, NULL, napi_default, NULL },
        { "close", NULL, do_close, NULL, NULL, NULL, napi_default, NULL }
    };
    if (napi_create_object(env, &obj) != napi_ok ||
        napi_define_properties(env, obj, 3, methods) != napi_ok ||
        napi_type_tag_object(env, obj, &engine_tag) != napi_ok ||
        napi_wrap(env, obj, id, release, NULL, NULL) != napi_ok) {
        release(env, id, NULL);
        return failure(env, TS_ENGINE_BUSY);
    }
    return obj;
}

NAPI_MODULE_INIT() {
    napi_property_descriptor desc = { "open", NULL, do_open, NULL, NULL, NULL, napi_default, NULL };
    if (napi_define_properties(env, exports, 1, &desc) != napi_ok)
        return failure(env, TS_ENGINE_BUSY);
    return exports;
}
