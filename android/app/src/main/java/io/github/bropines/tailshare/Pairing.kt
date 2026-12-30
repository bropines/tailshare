// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import java.net.URLDecoder
import java.net.URLEncoder

private val digits = Regex("[0-9a-f]{64}")
private val stableNode = Regex("[A-Za-z0-9_-]{1,128}")

internal data class Peer(val id: String, val ip: String, val fp: String) {
    fun code() =
        "tailshare://pair?v=1&id=" +
            URLEncoder.encode(id, "UTF-8") +
            "&fp=$fp" +
            if (id.startsWith("lan:")) "&ip=$ip" else ""
}

internal fun parseCode(raw: String, remoteIP: String, vpn: Boolean): Peer? =
    runCatching {
            require(raw.length <= 512 && raw.startsWith("tailshare://pair?") && '#' !in raw)
            val fields = mutableMapOf<String, String>()
            for (field in raw.substringAfter('?').split('&')) {
                val key = field.substringBefore('=')
                require(key in setOf("id", "v", "fp", "ip") && key !in fields)
                fields[key] = URLDecoder.decode(field.substringAfter('=', ""), "UTF-8")
            }
            require(fields["v"] == "1")
            val id = fields.getValue("id")
            val fp = fields.getValue("fp")
            require(digits.matches(fp))
            val ip =
                if (vpn) {
                    require("ip" !in fields && stableNode.matches(id))
                    remoteIP
                } else {
                    fields.getValue("ip").also { require(id == "lan:$it") }
                }
            val octets =
                ip.split('.').map {
                    it.toInt().also { n -> require(n in 0..255 && n.toString() == it) }
                }
            require(octets.size == 4)
            require(
                if (vpn) octets[0] == 100 && octets[1] in 64..127
                else
                    octets[0] == 10 ||
                        octets[0] == 192 && octets[1] == 168 ||
                        octets[0] == 172 && octets[1] in 16..31
            )
            Peer(id, ip, fp)
        }
        .getOrNull()

internal fun safeName(value: String): String {
    val clean =
        value
            .filterNot {
                it.isISOControl() || it in "/\\:*?\"<>|" || it.category == CharCategory.FORMAT
            }
            .trim()
    if (clean.isEmpty() || clean == "." || clean == "..") return "TailShare.bin"
    val ext =
        clean
            .substringAfterLast('.', "")
            .takeIf { it.isNotEmpty() && it.toByteArray().size <= 32 }
            ?.let { ".$it" }
            .orEmpty()
    val base = clean.removeSuffix(ext)
    var bytes = ext.toByteArray().size
    var i = 0
    while (i < base.length) {
        val code = base.codePointAt(i)
        bytes +=
            when {
                code <= 127 -> 1
                code <= 2047 -> 2
                code <= 65535 -> 3
                else -> 4
            }
        if (bytes > 240) break
        i += Character.charCount(code)
    }
    return base.substring(0, i).trimEnd() + ext
}

// Only remove the selected leaf. File.delete refuses to remove nonempty directories.
internal fun removePrivate(inbox: java.io.File, file: java.io.File): String? {
    val path = file.toPath().normalize()
    val root = inbox.toPath().normalize()
    require(path.startsWith(root) && path != root)
    val batch = root.resolve(root.relativize(path).getName(0)).toFile()
    require(batch.name.endsWith(".bin"))
    if (!file.isDirectory && !file.delete()) return null
    if (batch.isDirectory) batch.walkBottomUp().filter { it.isDirectory }.forEach { it.delete() }
    return batch.name.takeUnless { batch.exists() }
}
