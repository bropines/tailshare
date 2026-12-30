package io.github.bropines.tailshare

import org.junit.Assert.*
import org.junit.Test

class PairingTest {
    private val fp = "ab".repeat(32)
    private val lan = Peer("lan:192.168.3.2", "192.168.3.2", fp)
    private val vpn = Peer("nSelf_abc", "100.65.1.2", fp)

    @Test
    fun crossPlatform() {
        assertEquals(lan, parseCode(lan.code(), "", false))
        assertEquals(vpn, parseCode(vpn.code(), vpn.ip, true))
        assertNull(parseCode(lan.code(), vpn.ip, true))
        assertNull(parseCode(vpn.code(), lan.ip, false))
    }

    @Test
    fun ambiguousCodes() {
        for (x in listOf("&id=another", "&fp=$fp", "&ip=x", "&v=1", "&other=x", "#extra", "%")) {
            assertNull(parseCode(lan.code() + x, "", false))
        }
        assertNull(parseCode(lan.copy(ip = "192.168.3.3").code(), "", false))
        assertNull(parseCode(lan.copy(fp = "ff").code(), "", false))
    }

    @Test
    fun routes() {
        for (ip in
            listOf(
                "127.0.0.1",
                "8.8.8.8",
                "100.63.1.1",
                "100.128.1.1",
                "100.64.01.2",
                "100.64.1.256",
                "100.64.1",
            )) {
            assertNull(parseCode(vpn.code(), ip, true))
        }
    }

    @Test
    fun filename() {
        assertEquals("TailShare.bin", safeName(".."))
        assertEquals("photo.png", safeName("/photo\u202e.png"))
    }

    @Test
    fun utf8Name() {
        val clean = safeName("a:*?\"<>|" + "Д😅".repeat(90) + ".bin")
        assertTrue(clean.toByteArray().size <= 240)
        assertTrue(clean.startsWith("aД"))
        assertTrue(clean.endsWith(".bin"))
        assertEquals(clean, clean.toByteArray().toString(Charsets.UTF_8))
    }

    @get:org.junit.Rule val tmp = org.junit.rules.TemporaryFolder()

    @Test
    fun cleanup() {
        val root = tmp.newFolder()
        val batch = root.resolve("batch.bin")
        val first = batch.resolve("sub/first")
        val last = batch.resolve("other/last")
        for (f in listOf(first, last)) {
            f.parentFile!!.mkdirs()
            f.writeText("test")
        }
        assertNull(removePrivate(root, first))
        assertTrue(last.exists())
        assertFalse(first.parentFile!!.exists())
        assertEquals(batch.name, removePrivate(root, last))
        assertFalse(batch.exists())
        batch.resolve("empty").mkdirs()
        assertEquals(batch.name, removePrivate(root, batch))
        assertTrue(root.exists())
    }
}
