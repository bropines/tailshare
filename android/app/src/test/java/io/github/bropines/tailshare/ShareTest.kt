// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.nio.file.Files
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.*
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class ShareTest {
    @Test
    fun mergeNeverTruncatesDraft() {
        val old = ShareDraft("first", emptyList())
        val addition = ShareDraft("second", emptyList())
        assertEquals("first\nsecond", mergeShares(old, addition)?.text)
        assertNull(mergeShares(ShareDraft("я".repeat(32768), emptyList()), addition))
        assertEquals("first", old.text)
    }

    @get:Rule val tmp = TemporaryFolder()

    @Test
    fun textAndMixedAttachments() {
        val parts = ShareParts<String>()
        parts.text("Снимок")
        parts.add("content://photos/1")
        parts.add("content://movies/2")
        parts.add("content://docs/3")
        parts.text(StringBuilder("Снимок"))
        parts.text("https://example.org")
        parts.add("content://photos/1")
        val (text, files) = parts.finish()
        assertEquals("Снимок\nhttps://example.org", text)
        assertEquals(listOf("content://photos/1", "content://movies/2", "content://docs/3"), files)
        assertFalse(singleWebLink(text))
    }

    @Test
    fun limitsRejectTheWholeSelection() {
        val parts = ShareParts<Int>()
        assertThrows(IllegalArgumentException::class.java) { parts.finish() }
        repeat(32) { parts.add(it) }
        parts.add(0)
        assertEquals(32, parts.finish().second.size)
        assertThrows(IllegalArgumentException::class.java) { parts.add(32) }
        val other = ShareParts<String>()
        other.text("𝔸".repeat(16384))
        assertThrows(IllegalArgumentException::class.java) { other.text("x") }
        assertThrows(IllegalArgumentException::class.java) {
            ShareParts<Int>().text("prefix\u0000suffix")
        }
    }

    @Test
    fun linksAreConservative() {
        assertTrue(singleWebLink("https://example.org/a?b=c#d"))
        for (v in
            listOf(
                "https://a https://b",
                "https://u@a",
                "tg://name",
                "content://files/2",
                "javascript:x",
                "https://x/\u202e",
                "https://x/" + "a".repeat(16384),
            )) {
            assertFalse(singleWebLink(v))
        }
    }

    @Test
    fun grantOnlyCompletedInboxLeaves() {
        val inbox = tmp.newFolder()
        val key = "e".repeat(32) + ".bin"
        val batch = inbox.resolve(key).apply { mkdirs() }
        val leaf = batch.resolve("a.txt").apply { writeText("data") }
        val partial = inbox.resolve(".hidden.part").apply { writeText("private") }
        assertEquals(leaf, verifiedInboxFile(inbox, "$key/a.txt"))
        Files.createSymbolicLink(batch.resolve("link").toPath(), partial.toPath())
        for (path in
            listOf(
                key,
                ".hidden.part",
                "$key/../.hidden.part",
                "$key/link",
                "$key/./a.txt",
                "$key//a.txt",
                "/etc/passwd",
                "../identity.pem",
            )) {
            assertThrows(IllegalArgumentException::class.java) { verifiedInboxFile(inbox, path) }
        }
    }

    @Test
    fun limitedTemporaryStorage() {
        val mib = 1L shl 20
        assertEquals(256 * mib, stageBudget(8192 * mib, 8192 * mib))
        assertEquals(0L, stageBudget(8192 * mib, 30 * mib))
        assertEquals(5 * mib, stageBudget(8192 * mib, 37 * mib))
        assertEquals(1 * mib, stageBudget(1 * mib, 1024 * mib))
        val data = ByteArray(131073) { (it * 3).toByte() }
        fun copy(limit: Long): ByteArray {
            val src = ByteArrayInputStream(data)
            val dst = ByteArrayOutputStream()
            runBlocking { copyLimited(limit, src::read) { buf, count -> dst.write(buf, 0, count) } }
            return dst.toByteArray()
        }
        assertArrayEquals(data, copy(data.size.toLong()))
        assertThrows(IOException::class.java) { copy(data.size - 1L) }
    }

    @Test
    fun cancelProviderAndCloseLateResult() = runBlocking {
        val started = CompletableDeferred<Unit>()
        val released = CountDownLatch(1)
        val closed = CompletableDeferred<Unit>()
        val query =
            launch(Dispatchers.IO) {
                watchProvider({ released.countDown() }) {
                    started.complete(Unit)
                    check(released.await(5, TimeUnit.SECONDS))
                    java.io.Closeable { closed.complete(Unit) }.use { ensureActive() }
                }
            }
        withTimeout(8000) {
            started.await()
            query.cancelAndJoin()
            closed.await()
        }
        assertTrue(query.isCancelled)
        var cancelled = false
        watchProvider({ cancelled = true }) { Unit }
        assertFalse(cancelled)
    }

    @Test
    fun snapshotDigest() = runBlocking {
        suspend fun fingerprint(bytes: String, step: Int): String {
            val src = ByteArrayInputStream(bytes.toByteArray())
            return copyLimited(1024, { src.read(it, 0, step) }) { _, _ -> }
        }
        val version = fingerprint("abc", 1)
        assertEquals("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", version)
        assertEquals(version, fingerprint("abc", 3))
        assertNotEquals(version, fingerprint("abd", 1))
    }
}
