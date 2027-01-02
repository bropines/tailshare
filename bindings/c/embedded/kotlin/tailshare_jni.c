#include <jni.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "../reply_slot.h"

static void fail(JNIEnv *env, int code) {
    char msg[64];
    snprintf(msg,sizeof(msg),"TailShare ABI status %d", code);
    jclass ex = (*env)->FindClass(env, "java/lang/IllegalStateException");
    if (ex) (*env)->ThrowNew(env, ex, msg);
}

// Own a native copy to avoid pinning Java arrays during a blocking poll.
static char *request(JNIEnv *env, jbyteArray input, size_t *len) {
    jsize n = input ? (*env)->GetArrayLength(env, input) : 0;
    if (n <= 0 || (size_t)n > TS_ENGINE_REQUEST_LIMIT) { fail(env, TS_ENGINE_INVALID); return NULL; }
    char *buf = malloc((size_t)n);
    if (!buf) { fail(env, TS_ENGINE_BUSY); return NULL; }
    (*env)->GetByteArrayRegion(env, input, 0, n, (jbyte*)buf);
    if ((*env)->ExceptionCheck(env)) { free(buf); return NULL; }
    *len = (size_t)n;
    return buf;
}

JNIEXPORT jlong JNICALL Java_org_tailshare_sdk_TailShare_openEngine(JNIEnv *env, jobject self, jbyteArray input) {
    (void)self;
    if (ts_engine_version()!=TS_ENGINE_ABI_VERSION) { fail(env,TS_ENGINE_INVALID); return 0; }
    size_t n;
    char *buf = request(env,input,&n);
    if (!buf) return 0;
    uint64_t id = 0;
    int rc = ts_engine_open(buf,n,&id);
    free(buf);
    if (rc) fail(env,rc);
    return (jlong)id;
}

JNIEXPORT jbyteArray JNICALL Java_org_tailshare_sdk_TailShare_callEngine(JNIEnv *env, jobject self, jlong id, jbyteArray input) {
    (void)self;
    size_t n;
    char *buf = request(env,input,&n);
    if (!buf) return NULL;
    char *out = ts_reply_take();
    int rc = out ? ts_engine_call((uint64_t)id,buf,n,out,TS_ENGINE_REPLY_CAPACITY) : TS_ENGINE_BUSY;
    free(buf);
    jbyteArray result = NULL;
    jsize size = rc ? 0 : (jsize)ts_reply_length(out);
    if (rc) fail(env,rc);
    else if (size == (jsize)TS_ENGINE_REPLY_CAPACITY) fail(env, TS_ENGINE_INVALID);
    else {
        result = (*env)->NewByteArray(env,size);
        if (result) (*env)->SetByteArrayRegion(env,result,0,size,(jbyte*)out);
    }
    ts_reply_put(out);
    return result;
}

JNIEXPORT void JNICALL Java_org_tailshare_sdk_TailShare_closeEngine(JNIEnv *env, jobject self, jlong id) {
    (void)env; (void)self;
    ts_engine_close((uint64_t)id);
}
