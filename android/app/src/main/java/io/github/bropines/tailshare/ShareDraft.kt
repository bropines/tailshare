// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import android.content.Intent
import android.net.Uri
import java.net.URI

internal data class ShareDraft(val text: String, val files: List<Uri>)

internal fun singleWebLink(text: String): Boolean {
    if (text.toByteArray().size > 16384 || text.any { it.category == CharCategory.FORMAT })
        return false
    val link = runCatching { URI(text) }.getOrNull() ?: return false
    return (link.scheme.equals("https", true) || link.scheme.equals("http", true)) &&
        !link.host.isNullOrEmpty() &&
        link.userInfo == null
}

// ClipData commonly mirrors EXTRA_STREAM and EXTRA_TEXT. Preserve the order
// of distinct attachments without opening a provider or coercing URIs to text.
internal class ShareParts<T> {
    private val texts = linkedSetOf<String>()
    private val streams = linkedSetOf<T>()
    private var bytes = 0

    fun text(part: CharSequence?) {
        if (part.isNullOrEmpty()) return
        require(part.length <= 65536)
        val plain = part.toString()
        require('\u0000' !in plain)
        if (texts.add(plain)) {
            bytes += plain.toByteArray().size + if (texts.size == 1) 0 else 1
            require(bytes <= 65536)
        }
    }

    fun add(item: T) {
        streams.add(item)
        require(streams.size <= 32)
    }

    fun finish(): Pair<String, List<T>> {
        require(texts.isNotEmpty() || streams.isNotEmpty())
        return texts.joinToString("\n") to streams.toList()
    }
}

internal fun acceptableContent(uri: Uri): Boolean {
    val host = uri.authority ?: return false
    return uri.scheme == "content" &&
        host.isNotBlank() &&
        !host.substringAfterLast('@').equals(InboxProvider.AUTHORITY, true)
}

@Suppress("DEPRECATION")
internal fun readShare(intent: Intent): ShareDraft {
    val parts = ShareParts<Uri>()
    fun attach(value: Any?) {
        require(value is Uri)
        if (acceptableContent(value)) parts.add(value)
        else {
            val url = value.toString()
            require(singleWebLink(url))
            parts.text(url)
        }
    }
    when (intent.action) {
        Intent.ACTION_PROCESS_TEXT ->
            parts.text(intent.getCharSequenceExtra(Intent.EXTRA_PROCESS_TEXT))
        Intent.ACTION_SEND,
        Intent.ACTION_SEND_MULTIPLE -> {
            val extras = intent.extras
            fun values(key: String, consume: (Any?) -> Unit) {
                when (val raw = extras?.get(key)) {
                    null -> Unit
                    is List<*> -> {
                        require(raw.size <= 64)
                        raw.filterNotNull().forEach(consume)
                    }
                    is Array<*> -> {
                        require(raw.size <= 64)
                        raw.filterNotNull().forEach(consume)
                    }
                    else -> consume(raw)
                }
            }
            values(Intent.EXTRA_TEXT) {
                require(it is CharSequence)
                parts.text(it)
            }
            values(Intent.EXTRA_STREAM, ::attach)
            intent.clipData?.let { clip ->
                require(clip.itemCount <= 64)
                repeat(clip.itemCount) {
                    val item = clip.getItemAt(it)
                    item.uri?.let(::attach)
                    parts.text(item.text)
                }
            }
        }
        else -> error("Unsupported share")
    }
    val (text, files) = parts.finish()
    return ShareDraft(text, files)
}

internal fun mergeShares(current: ShareDraft, incoming: ShareDraft): ShareDraft? {
    val combined = listOf(current.text, incoming.text).filter(String::isNotEmpty).joinToString("\n")
    val files = (current.files + incoming.files).distinct()
    if (files.size > 32 || combined.toByteArray().size > 65536) return null
    return ShareDraft(combined, files)
}
