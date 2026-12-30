package org.tailshare.sdk

import java.io.Closeable

/** UTF-8 JSON v1. Check reply.code. Use one poller on a background dispatcher. */
class TailShare(config: String) : Closeable {
    private external fun openEngine(config: ByteArray): Long
    private external fun callEngine(handle: Long, request: ByteArray): ByteArray
    private external fun closeEngine(handle: Long)

    private val handle = openEngine(config.encodeToByteArray())
    fun call(request: String): String =
        callEngine(handle, request.encodeToByteArray()).decodeToString(throwOnInvalidSequence = true)
    override fun close() = closeEngine(handle)

    companion object {
        init { System.loadLibrary("tailshare_jni") }
    }
}
