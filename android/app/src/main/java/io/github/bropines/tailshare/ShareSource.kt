// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import android.os.ParcelFileDescriptor
import android.system.ErrnoException
import android.system.Os
import android.system.OsConstants
import android.system.StructPollfd
import java.io.File
import java.io.FileDescriptor
import java.io.IOException
import java.security.MessageDigest
import kotlinx.coroutines.*
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

private val staging = Mutex()

// The blocking provider call stays in the owning scope. Cancellation of
// the parent wakes the IO watcher while query/open is still in Binder. A
// finally block at the call site always closes a late cursor or descriptor.
internal suspend fun <T> watchProvider(cancel: () -> Unit, block: suspend () -> T): T =
    coroutineScope {
        val owner = coroutineContext.job
        val watcher =
            launch(Dispatchers.IO, start = CoroutineStart.UNDISPATCHED) {
                try {
                    awaitCancellation()
                } finally {
                    if (!owner.isActive) cancel()
                }
            }
        try {
            ensureActive()
            block()
        } finally {
            watcher.cancel()
        }
    }

internal fun stageBudget(quotaBytes: Long, freeBytes: Long): Long =
    minOf(256L shl 20, quotaBytes, freeBytes - (32L shl 20)).coerceAtLeast(0)

internal suspend fun copyLimited(
    limit: Long,
    read: (ByteArray) -> Int,
    write: (ByteArray, Int) -> Unit,
): String {
    val digest = MessageDigest.getInstance("SHA-256")
    require(limit > 0)
    val buffer = ByteArray(64 * 1024)
    var used = 0L
    while (true) {
        currentCoroutineContext().ensureActive()
        val n = read(buffer)
        if (n < 0) return digest.digest().joinToString("") { "%02x".format(it) }
        require(n in 1..buffer.size)
        if (n > limit - used) throw IOException("Document exceeds temporary storage limit")
        digest.update(buffer, 0, n)
        write(buffer, n)
        used += n
    }
}

// Input is a stream instead of a regular FD. Poll in short intervals so a
// stalled document provider cannot indefinitely block a paused transfer.
private inline fun retryInterrupted(context: kotlin.coroutines.CoroutineContext, action: () -> Int): Int {
    while (true) {
        context.ensureActive()
        try {
            return action()
        } catch (e: ErrnoException) {
            if (e.errno != OsConstants.EINTR) throw e
        }
    }
}

private suspend fun copyPipe(source: FileDescriptor, dest: FileDescriptor, limit: Long): String {
    val p =
        StructPollfd().apply {
            fd = source
            events = OsConstants.POLLIN.toShort()
        }
    var idle = 0
    val job = currentCoroutineContext()
    return copyLimited(
        limit,
        { buffer ->
            while (retryInterrupted(job) { Os.poll(arrayOf(p), 250) } == 0) {
                job.ensureActive()
                if (++idle >= 120) throw IOException("Document provider timed out")
            }
            idle = 0
            retryInterrupted(job) { Os.read(source, buffer, 0, buffer.size) }.takeUnless { it == 0 } ?: -1
        },
        { buffer, count ->
            var offset = 0
            while (offset < count) {
                val n = retryInterrupted(job) { Os.write(dest, buffer, offset, count - offset) }
                if (n <= 0) throw IOException("Temporary write failed")
                offset += n
            }
        },
    )
}

// A regular document stays zero-copy. An unlinked temporary inode disappears
// on close or process death and cannot become a persistent outgoing cache.
internal suspend fun withSendSource(
    source: ParcelFileDescriptor,
    dir: File,
    quotaBytes: Long,
    preparing: suspend () -> Unit,
    send: (Int, String) -> Unit,
) {
    val fd = source.fileDescriptor
    val mode = Os.fstat(fd).st_mode
    if (OsConstants.S_ISREG(mode)) {
        currentCoroutineContext().ensureActive()
        send(source.fd, "")
        return
    }
    require(OsConstants.S_ISFIFO(mode) || OsConstants.S_ISSOCK(mode))
    staging.withLock {
        preparing()
        val budget = stageBudget(quotaBytes, dir.usableSpace)
        if (budget == 0L) throw IOException("Insufficient temporary storage")
        val tmp = File.createTempFile("outgoing-", ".tmp", dir)
        try {
            ParcelFileDescriptor.open(tmp, ParcelFileDescriptor.MODE_READ_WRITE).use { local ->
                check(tmp.delete())
                val version = copyPipe(fd, local.fileDescriptor, budget)
                // Reliable pipes may report an I/O failure only after EOF.
                // Never offer a provider-truncated copy as a complete file.
                source.checkError()
                currentCoroutineContext().ensureActive()
                Os.lseek(local.fileDescriptor, 0, OsConstants.SEEK_SET)
                send(local.fd, version)
            }
        } finally {
            tmp.delete()
        }
    }
}
