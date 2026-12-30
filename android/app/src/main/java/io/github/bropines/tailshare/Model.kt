// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import android.app.Application
import android.content.Context
import android.content.Intent
import android.net.*
import android.os.CancellationSignal
import android.provider.OpenableColumns
import androidx.compose.runtime.*
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import bridge.Bridge
import bridge.Session
import java.io.File
import java.net.Inet4Address
import kotlinx.coroutines.*
import org.json.JSONArray
import org.json.JSONObject

internal data class Route(val network: Network, val prefix: String, val vpn: Boolean) {
    val ip
        get() = prefix.substringBefore('/')
}

internal data class Offer(
    val id: String,
    val peer: String,
    val name: String,
    val kind: String,
    val size: Long,
    val accepted: Boolean = false,
    val done: Long = 0,
)

internal data class Received(val file: File, val name: String, val emptyFolder: Boolean = false)

internal data class Entry(val key: String, val name: String, val size: Long)

internal data class Message(val peer: String, val text: String, val link: Boolean)

private val io = Dispatchers.IO

internal class Model(app: Application) : AndroidViewModel(app) {
    private val prefs = app.getSharedPreferences("settings", 0)
    private val cm = app.getSystemService(ConnectivityManager::class.java)
    private val resolver = app.contentResolver
    private val ru = app.resources.configuration.locales[0].language == "ru"

    fun l(en: String, ru: String) = if (this.ru) ru else en

    var routes by mutableStateOf<List<Route>>(emptyList())
    var selected by mutableStateOf<Route?>(null)
    var self by mutableStateOf(prefs.getString("node", "").orEmpty())
    var quota by mutableStateOf(prefs.getString("quota", "8192").orEmpty())
    var rate by mutableStateOf(prefs.getString("rate", "0").orEmpty())
    var streams by mutableStateOf(prefs.getString("streams", "0").orEmpty())
    var eco by mutableStateOf(prefs.getBoolean("eco", true))
    var compression by mutableStateOf(prefs.getBoolean("compression", false))
    var prehash by mutableStateOf(prefs.getBoolean("prehash", false))
    var visible by mutableStateOf(false)
    var policy by mutableStateOf(prefs.getString("acl", "").orEmpty())
    var own by mutableStateOf<Peer?>(null)
    var trusted by mutableStateOf<List<Peer>>(emptyList())
    var found by mutableStateOf<List<Peer>>(emptyList())
    var recipient by mutableStateOf<Peer?>(null)
    var tab by mutableIntStateOf(0)
    var text by mutableStateOf("")
    var links by mutableStateOf(false)
    var files by mutableStateOf<List<Uri>>(emptyList())
    var pendingShare by mutableStateOf<ShareDraft?>(null)
        private set

    private var task: Job? = null
    var offers by mutableStateOf<List<Offer>>(emptyList())
    var messages by mutableStateOf<List<Message>>(emptyList())
    var downloads by mutableStateOf<List<Received>>(emptyList())
    var entries by mutableStateOf<List<Entry>>(emptyList())
    var status by mutableStateOf("")
    var starting by mutableStateOf(false)
    var busy by mutableStateOf(false)
    var progress by mutableStateOf("")
    var exporting by mutableStateOf<Received?>(null)
    private var session: Session? = null
    private var serial = 0
    private val root = File(app.noBackupFilesDir, "tailshare")
    private val inbox = File(root, "inbox")
    private var closing: Job? = null
    val canEdit
        get() = !starting && !busy && offers.isEmpty()

    val connected
        get() = own != null

    private val callback =
        object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) = update()

            override fun onLost(network: Network) = update()

            override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) =
                update()

            private fun update() {
                viewModelScope.launch { refresh() }
            }
        }

    init {
        cm.registerNetworkCallback(
            NetworkRequest.Builder()
                .removeCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                .removeCapability(NetworkCapabilities.NET_CAPABILITY_TRUSTED)
                .removeCapability(NetworkCapabilities.NET_CAPABILITY_NOT_RESTRICTED)
                .build(),
            callback,
        )
        refresh()
        scan()
    }

    @Suppress("DEPRECATION")
    fun refresh() {
        routes =
            cm.allNetworks.flatMap { network ->
                val cap = cm.getNetworkCapabilities(network) ?: return@flatMap emptyList()
                val vpn = cap.hasTransport(NetworkCapabilities.TRANSPORT_VPN)
                if (
                    !vpn &&
                        !cap.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) &&
                        !cap.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)
                )
                    return@flatMap emptyList()
                cm.getLinkProperties(network)?.linkAddresses.orEmpty().mapNotNull { address ->
                    val ip = address.address as? Inet4Address ?: return@mapNotNull null
                    val raw = ip.address
                    val overlay = raw[0].toInt() == 100 && raw[1].toInt() in 64..127
                    if (if (vpn) !overlay else !ip.isSiteLocalAddress || address.prefixLength > 30)
                        null
                    else Route(network, "${ip.hostAddress}/${address.prefixLength}", vpn)
                }
            }
        if (selected != null && selected !in routes) {
            stop()
            selected = null
            status = l("Network changed. Select again.", "Сеть изменилась. Выберите заново.")
        }
    }

    override fun onCleared() {
        cm.unregisterNetworkCallback(callback)
        stop()
    }

    private fun profile(route: Route) = if (route.vpn) "ts-$self" else "lan-${route.prefix}"

    private fun loadPins(route: Route): List<Peer> {
        val raw = JSONArray(prefs.getString(profile(route), "[]"))
        return List(raw.length()) { i ->
            val o = raw.getJSONObject(i)
            Peer(o.getString("ID"), o.getString("IP"), o.getString("FP"))
        }
    }

    private fun pins(peers: List<Peer>) =
        JSONArray()
            .apply {
                for (p in peers) put(JSONObject().put("ID", p.id).put("IP", p.ip).put("FP", p.fp))
            }
            .toString()

    fun stop() {
        task?.cancel()
        task = null
        serial++
        val old = session
        session = null
        own = null
        recipient = null
        found = emptyList()
        trusted = emptyList()
        offers = emptyList()
        entries = emptyList()
        busy = false
        progress = ""
        starting = false
        if (old != null) closing = CoroutineScope(io).launch { old.close() }
        status = ""
    }

    fun start(changes: List<Peer>? = null) {
        if (!canEdit) return
        val route = selected ?: return
        val id = if (route.vpn) self.trim() else "lan:${route.ip}"
        val q = quota.toLongOrNull()?.takeIf { it in 1..8388608 }
        val r = rate.toLongOrNull()?.takeIf { it == 0L || it in 64..1073741824 }
        val n = streams.toLongOrNull()?.takeIf { it in 0..32 }
        if (id.isBlank() || q == null || r == null || n == null) {
            status = l("Check ID and limits.", "Проверьте ID и лимиты.")
            return
        }
        stop()
        self = self.trim()
        val token = serial
        starting = true
        val newPins = changes ?: loadPins(route)
        val raw = pins(newPins)
        val config = policy
        val low = eco
        val compress = compression
        val hash = prehash
        val advertise = visible
        val key = profile(route)
        viewModelScope.launch {
            var opened: Session? = null
            try {
                closing?.join()
                if (token != serial) return@launch
                withContext(io) {
                    opened =
                        Bridge.open(
                            root.path,
                            route.prefix,
                            id,
                            raw,
                            config,
                            q shl 20,
                            r shl 10,
                            n,
                            low,
                            compress,
                            hash,
                            advertise,
                        )
                }
                if (token != serial) return@launch
                val s = checkNotNull(opened)
                check(
                    withContext(io) {
                        prefs
                            .edit()
                            .putString("node", if (route.vpn) id else self)
                            .putString("quota", q.toString())
                            .putString("rate", r.toString())
                            .putString("streams", n.toString())
                            .putBoolean("eco", low)
                            .putBoolean("compression", compress)
                            .putBoolean("prehash", hash)
                            .putString("acl", config)
                            .putString(key, raw)
                            .commit()
                    }
                )
                if (token != serial) return@launch
                session = s
                opened = null
                own = Peer(id, route.ip, s.fingerprint())
                trusted = newPins
                starting = false
                while (isActive && session === s) {
                    val ev = withContext(io) { JSONObject(s.next()) }
                    if (session === s) event(ev)
                }
            } catch (e: Exception) {
                if (token == serial) {
                    stop()
                    status =
                        l(
                            "Could not keep the listener open. Check port 28116, network and ACL.",
                            "Не удалось запустить приём. Проверьте порт 28116, сеть и ACL.",
                        ) + " " + e.message.orEmpty().take(160)
                }
            } finally {
                withContext(io + NonCancellable) { opened?.close() }
            }
        }
    }

    fun selectPeer(p: Peer) {
        recipient = p
        entries = emptyList()
    }

    fun pin(p: Peer) {
        if (
            p.id == own?.id ||
                p.fp == own?.fp ||
                trusted.any { it.fp == p.fp || it.id == p.id || it.ip == p.ip }
        ) {
            status =
                l(
                    "Duplicate or changed key. Check both devices and remove the old pairing first.",
                    "Повтор или смена ключа. Сверьте устройства и удалите старую привязку.",
                )
            return
        }
        start(trusted + p)
    }

    fun unpin(p: Peer) {
        if (!canEdit) return
        val next = trusted - p
        val key = profile(selected ?: return)
        stop()
        val token = serial
        starting = true
        viewModelScope.launch {
            val saved = withContext(io) { prefs.edit().putString(key, pins(next)).commit() }
            if (token != serial) return@launch
            starting = false
            if (saved) start(next)
            else
                status =
                    l(
                        "Unable to save. Keep receiver stopped.",
                        "Не удалось сохранить. Оставьте приём выключенным.",
                    )
        }
    }

    private fun event(e: JSONObject) {
        val id = e.optString("ID")
        val type = e.optString("Type")
        val total = e.optLong("Total")
        val sender = e.optString("PeerID")
        val done = e.optLong("Done")
        if (e.optBoolean("Outgoing")) {
            if (type == "progress") progress = "${done/1024} / ${total/1024} KiB"
            if (type == "hashing") progress = l("Hashing…", "Подсчёт хеша…")
            return
        }
        when (type) {
            "offer" -> {
                offers += Offer(id, sender, e.optString("Name"), e.getString("Kind"), total)
                tab = 1
            }
            "progress" -> offers = offers.map { if (it.id == id) it.copy(done = done) else it }
            "received" -> {
                offers = offers.filterNot { it.id == id }
                val path = e.optString("Path")
                if (path.isNotBlank()) {
                    prefs
                        .edit()
                        .putString("file:" + File(path).name, safeName(e.optString("Name")))
                        .apply()
                    scan()
                } else {
                    val url = e.optString("URL")
                    messages =
                        (listOf(
                                Message(
                                    sender,
                                    url.ifEmpty { e.optString("Text") },
                                    url.isNotEmpty(),
                                )
                            ) + messages)
                            .take(16)
                }
                status = l("Received", "Получено")
            }
            "expired",
            "cancelled",
            "failed" -> {
                offers = offers.filterNot { it.id == id }
                status = l("Transfer interrupted or declined.", "Передача прервана или отклонена.")
            }
            "events-overflow" -> {
                scan()
                status = l("Some notifications were missed. Check your inbox.", "Часть уведомлений пропущена. Проверьте входящие.")
            }
            "discovery-error" ->
                status =
                    l(
                        "Discovery unavailable. Manual pairing still works.",
                        "Поиск недоступен. Используйте ручное сопряжение.",
                    )
        }
    }

    fun decide(o: Offer, action: String) {
        val s = session ?: return
        runCatching { s.decide(o.id, action) }
            .onSuccess {
                offers =
                    if (action == "accept")
                        offers.map { if (it.id == o.id) o.copy(accepted = true) else it }
                    else offers.filterNot { it.id == o.id }
            }
            .onFailure { status = l("Request expired", "Срок запроса истёк") }
    }

    private var scanID = 0

    private fun scan() {
        val token = ++scanID
        viewModelScope.launch {
            val rows =
                withContext(io) {
                    inbox
                        .listFiles()
                        .orEmpty()
                        .filter { it.name.endsWith(".bin") && !it.isHidden }
                        .flatMap { item ->
                            val title = prefs.getString("file:" + item.name, null)
                            if (item.isDirectory)
                                item
                                    .walkTopDown()
                                    .filter { it.isFile }
                                    .map { Received(it, it.relativeTo(item).path) }
                                    .toList()
                                    .ifEmpty { listOf(Received(item, title ?: item.name, true)) }
                            else listOf(Received(item, title ?: item.name))
                        }
                        .sortedByDescending { it.file.lastModified() }
                }
            if (token == scanID) downloads = rows
        }
    }

    fun delete(entry: Received) {
        if (entry !in downloads || entry == exporting) return
        viewModelScope.launch {
            withContext(io) {
                removePrivate(inbox, entry.file)?.let { prefs.edit().remove("file:" + it).apply() }
            }
            scan()
        }
    }

    fun save(uri: Uri?) {
        val item = exporting ?: return
        if (uri == null) {
            exporting = null
            return
        }
        viewModelScope.launch {
            val ok =
                withContext(io) {
                    runCatching {
                            check(item in downloads && uri.scheme == "content")
                            item.file.inputStream().use { src ->
                                checkNotNull(resolver.openOutputStream(uri, "wt")).use {
                                    src.copyTo(it)
                                }
                            }
                        }
                        .isSuccess
                }
            exporting = null
            status =
                if (ok) l("Saved", "Сохранено")
                else
                    l(
                        "Save failed. Check destination.",
                        "Не удалось сохранить. Проверьте назначение.",
                    )
        }
    }

    fun clearPartials() {
        viewModelScope.launch {
            val size =
                withContext(io) { runCatching { Bridge.clearPartials(root.path) }.getOrDefault(-1) }
            status =
                if (size >= 0) l("Removed $size bytes", "Удалено байт — $size")
                else l("Nothing removed", "Ничего не удалено")
        }
    }

    private fun runTask(work: suspend (Session) -> Unit) {
        if (busy) return
        val s = session ?: return
        busy = true
        status = ""
        progress = ""
        task =
            viewModelScope.launch {
                try {
                    work(s)
                    if (session === s) status = l("Done", "Готово")
                } catch (e: CancellationException) {
                    if (session === s)
                        status =
                            l(
                                "Interrupted. Check the recipient before retrying.",
                                "Прервано. Проверьте результат у получателя перед повтором.",
                            )
                    throw e
                } catch (e: Exception) {
                    if (session === s)
                        status = l("Failed. ", "Ошибка. ") + e.message.orEmpty().take(160)
                } finally {
                    if (session === s) {
                        busy = false
                        progress = ""
                    }
                }
            }
    }

    fun pause() {
        task?.cancel()
        session?.pause()
    }

    fun discover() = runTask { s ->
        val list = withContext(io) { JSONArray(s.discover()) }
        if (session === s)
            found =
                List(list.length()) { i ->
                    val o = list.getJSONObject(i)
                    val id = o.getString("id")
                    Peer(id, id.removePrefix("lan:"), o.getString("fingerprint"))
                }
    }

    private suspend fun <T> withSignal(block: suspend (CancellationSignal) -> T): T {
        val signal = CancellationSignal()
        return watchProvider(signal::cancel) { block(signal) }
    }

    suspend fun displayName(uri: Uri): String =
        withContext(io) {
            if (!acceptableContent(uri)) return@withContext "TailShare.bin"
            val name =
                try {
                    withSignal { signal ->
                        resolver
                            .query(
                                uri,
                                arrayOf(OpenableColumns.DISPLAY_NAME),
                                null,
                                null,
                                null,
                                signal,
                            )
                            ?.use { cursor ->
                                val idx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                                if (idx >= 0 && cursor.moveToFirst()) cursor.getString(idx)
                                else null
                            }
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (_: RuntimeException) {
                    ensureActive()
                    null
                }
            safeName(name.orEmpty())
        }

    fun send() {
        val target = recipient ?: return
        val paths = files
        val value = text
        val isLink = links
        runTask { s ->
            val generation = s.generation()
            if (value.isNotEmpty()) {
                withContext(io) { s.sendText(target.id, value, isLink) }
                if (session === s) {
                    text = ""
                    links = false
                }
            }
            for (uri in paths) {
                withContext(io) {
                    require(acceptableContent(uri))
                    val name = displayName(uri)
                    withSignal { signal ->
                        checkNotNull(resolver.openFileDescriptor(uri, "r", signal)).use { fd ->
                            ensureActive()
                            // Local extension lookup avoids a second provider call:
                            // ContentResolver.getType cannot be cancelled.
                            val media =
                                android.webkit.MimeTypeMap.getSingleton()
                                    .getMimeTypeFromExtension(
                                        name.substringAfterLast('.', "").lowercase()
                                    )
                                    .orEmpty()
                            withSendSource(
                                fd,
                                getApplication<Application>().cacheDir,
                                (quota.toLongOrNull() ?: 1L) shl 20,
                                preparing = {
                                    withContext(Dispatchers.Main) {
                                        if (session === s)
                                            progress =
                                                l(
                                                    "Preparing temporary copy…",
                                                    "Подготовка временной копии…",
                                                )
                                    }
                                },
                            ) { source, version ->
                                s.sendFile(
                                    target.id,
                                    name,
                                    media,
                                    source.toLong(),
                                    version,
                                    generation,
                                )
                            }
                        }
                    }
                }
                if (session === s) files = files - uri
            }
        }
    }

    fun listDrive() {
        val p = recipient ?: return
        runTask { s ->
            val list = withContext(io) { JSONArray(s.listDrive(p.id)) }
            if (session === s && recipient == p)
                entries =
                    List(list.length()) { i ->
                            val o = list.getJSONObject(i)
                            Entry(o.optString("id"), o.getString("name"), o.optLong("size"))
                        }
                        .filter { it.key.isNotEmpty() }
        }
    }

    fun get(entry: Entry) {
        val p = recipient ?: return
        if (entry !in entries) return
        runTask { s ->
            withContext(io) {
                val dest = File(s.download(p.id, entry.key))
                prefs
                    .edit()
                    .putString("file:" + dest.name, safeName(entry.name.substringAfterLast('/')))
                    .apply()
            }
            scan()
        }
    }

    fun share(intent: Intent) {
        if (
            intent.action !in
                listOf(Intent.ACTION_SEND, Intent.ACTION_SEND_MULTIPLE, Intent.ACTION_PROCESS_TEXT)
        )
            return
        if (pendingShare != null) {
            status = l("Review the pending share first.", "Сначала рассмотрите предыдущий запрос.")
            return
        }
        val draft = runCatching { readShare(intent) }.getOrNull()
        if (draft == null) {
            status =
                l(
                    "Could not import this selection. Limit: 32 files and 64 KiB of text.",
                    "Не удалось импортировать. Максимум 32 файла и 64 КиБ текста.",
                )
            return
        }
        pendingShare = draft
        if (!busy && text.isEmpty() && files.isEmpty()) resolveShare(true)
    }

    fun canCombine(draft: ShareDraft): Boolean = mergeShares(ShareDraft(text, files), draft) != null

    fun combineShare(draft: ShareDraft) {
        if (busy || draft !== pendingShare) return
        pendingShare = mergeShares(ShareDraft(text, files), draft) ?: return
        resolveShare(true)
    }

    fun resolveShare(replace: Boolean) {
        val draft = pendingShare ?: return
        if (replace && busy) return
        pendingShare = null
        if (!replace) return
        files = draft.files
        text = draft.text
        links = singleWebLink(text)
        recipient = null
        entries = emptyList()
        status = ""
        tab = 0
    }

    private fun chooser(context: Context, build: () -> Intent) {
        try {
            context.startActivity(Intent.createChooser(build(), null))
        } catch (_: Exception) {
            status = l("Cannot open Android Share.", "Не удалось открыть «Поделиться».")
        }
    }

    fun shareText(context: Context, value: String) {
        if (value.isEmpty()) return
        chooser(context) {
            Intent(Intent.ACTION_SEND).apply {
                type = "text/plain"
                putExtra(Intent.EXTRA_TEXT, value)
            }
        }
    }

    fun shareFile(context: Context, item: Received) {
        if (item !in downloads || item.emptyFolder) return
        chooser(context) { InboxProvider.shareIntent(inbox, item.file, item.name) }
    }
}
