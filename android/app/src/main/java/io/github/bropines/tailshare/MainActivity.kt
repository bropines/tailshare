// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import android.content.*
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts.*
import androidx.compose.foundation.Image
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.Send
import androidx.compose.material.icons.rounded.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.lifecycle.ViewModelProvider
import com.google.zxing.*
import com.google.zxing.common.HybridBinarizer
import kotlin.math.max
import kotlinx.coroutines.*

class MainActivity : ComponentActivity() {
    private val model by lazy { ViewModelProvider(this)[Model::class.java] }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        if (savedInstanceState == null) model.share(intent)
        setContent {
            val dark = isSystemInDarkTheme()
            val palette =
                when {
                    Build.VERSION.SDK_INT >= 31 ->
                        if (dark) dynamicDarkColorScheme(this) else dynamicLightColorScheme(this)
                    dark ->
                        darkColorScheme(
                            primary = Color(0xFF80E7D5),
                            secondaryContainer = Color(0xFF234A46),
                        )
                    else ->
                        lightColorScheme(
                            primary = Color(0xFF006B60),
                            secondaryContainer = Color(0xFFB7F3E9),
                        )
                }
            MaterialTheme(colorScheme = palette) { model.Content() }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        model.share(intent)
    }
}

private fun qr(value: String): Bitmap {
    val m = MultiFormatWriter().encode(value, BarcodeFormat.QR_CODE, 512, 512)
    val pixels =
        IntArray(512 * 512) {
            if (m[it % 512, it / 512]) android.graphics.Color.BLACK
            else android.graphics.Color.WHITE
        }
    return Bitmap.createBitmap(pixels, 512, 512, Bitmap.Config.ARGB_8888)
}

private fun readCode(c: Context, uri: Uri): String {
    require(uri.scheme == "content")
    val opts = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    val bytes = ByteArray(8 * 1024 * 1024)
    val size =
        checkNotNull(c.contentResolver.openInputStream(uri)).use { stream ->
            var used = 0
            while (used < bytes.size) {
                val read = stream.read(bytes, used, bytes.size - used)
                if (read < 0) break
                require(read > 0)
                used += read
            }
            require(used < bytes.size || stream.read() == -1)
            used
        }
    BitmapFactory.decodeByteArray(bytes, 0, size, opts)
    require(opts.outWidth in 1..8192 && opts.outHeight in 1..8192)
    opts.inJustDecodeBounds = false
    while (max(opts.outWidth, opts.outHeight) / opts.inSampleSize.coerceAtLeast(1) > 2048) opts
        .inSampleSize = opts.inSampleSize.coerceAtLeast(1) * 2
    val b = checkNotNull(BitmapFactory.decodeByteArray(bytes, 0, size, opts))
    val pixels = IntArray(b.width * b.height)
    b.getPixels(pixels, 0, b.width, 0, 0, b.width, b.height)
    val src = RGBLuminanceSource(b.width, b.height, pixels)
    return com.google.zxing.qrcode.QRCodeReader().decode(BinaryBitmap(HybridBinarizer(src))).text
}

@Composable
private fun Panel(title: String, content: @Composable ColumnScope.() -> Unit) {
    Surface(
        shape = MaterialTheme.shapes.large,
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(
                title,
                style = MaterialTheme.typography.titleMedium,
                color = MaterialTheme.colorScheme.primary,
            )
            content()
        }
    }
}

@Composable
private fun Hint(text: String) {
    Text(
        text,
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
}

@Composable
private fun Toggle(title: String, value: Boolean, change: (Boolean) -> Unit) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Text(title, Modifier.weight(1f))
        Switch(value, change)
    }
}

@Composable
private fun Field(label: String, value: String, onChange: (String) -> Unit) {
    OutlinedTextField(
        value,
        onChange,
        Modifier.fillMaxWidth(),
        label = { Text(label) },
        singleLine = true,
    )
}

private fun copy(c: Context, s: String) {
    c.getSystemService(ClipboardManager::class.java)
        .setPrimaryClip(ClipData.newPlainText("TailShare", s))
}

private data class Confirm(val title: String, val detail: String, val action: () -> Unit)

@Composable
private fun Model.Content() {
    val c = LocalContext.current
    val scope = rememberCoroutineScope()
    var confirm by remember { mutableStateOf<Confirm?>(null) }
    var code by remember(own) { mutableStateOf("") }
    var peerIP by remember(own) { mutableStateOf("") }
    val pick =
        rememberLauncherForActivityResult(OpenMultipleDocuments()) { uris ->
            if (!busy && uris.isNotEmpty()) {
                if (uris.size <= 32) {
                    files = uris.distinct()
                    status = ""
                } else status = l("Select at most 32 files.", "Выберите до 32 файлов.")
            }
        }
    val export =
        rememberLauncherForActivityResult(CreateDocument("application/octet-stream")) { save(it) }
    val qrPick =
        rememberLauncherForActivityResult(OpenDocument()) { uri ->
            if (uri != null)
                scope.launch {
                    val decoded =
                        withContext(Dispatchers.IO) { runCatching { readCode(c, uri) }.getOrNull() }
                    if (decoded == null || decoded.length > 512)
                        status = l("Cannot read QR code.", "Не удалось прочитать QR.")
                    else code = decoded
                }
        }
    val tabs =
        listOf(
            l("Send", "Обмен"),
            l("Inbox", "Приём"),
            l("Devices", "Связи"),
            "Drive",
            l("Setup", "Сеть"),
        )
    val icons =
        listOf(
            Icons.AutoMirrored.Rounded.Send,
            Icons.Rounded.Email,
            Icons.Rounded.Person,
            driveGlyph,
            Icons.Rounded.Settings,
        )
    val list = androidx.compose.foundation.lazy.rememberLazyListState()
    LaunchedEffect(tab) { list.scrollToItem(0) }
    Scaffold(modifier = Modifier.imePadding()) { pad ->
        Box(Modifier.fillMaxSize().padding(pad), contentAlignment = Alignment.TopCenter) {
            Column(Modifier.widthIn(max = 720.dp).fillMaxWidth().padding(horizontal = 16.dp)) {
                Row(
                    Modifier.fillMaxWidth().padding(vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Column(Modifier.weight(1f)) {
                        Text("TailShare", style = MaterialTheme.typography.headlineSmall)
                        Hint(own?.ip ?: l("Disconnected", "Нет подключения"))
                    }
                    if (connected)
                        OutlinedButton(
                            onClick = {
                                if (canEdit) stop()
                                else
                                    confirm =
                                        Confirm(
                                            l("Disconnect?", "Отключиться?"),
                                            l(
                                                "Active transfers will stop.",
                                                "Текущие передачи прервутся.",
                                            ),
                                        ) {
                                            stop()
                                        }
                            }
                        ) {
                            Text(l("Stop", "Остановить"))
                        }
                }
                if (status.isNotEmpty())
                    Surface(
                        onClick = { status = "" },
                        shape = RoundedCornerShape(14.dp),
                        color = MaterialTheme.colorScheme.secondaryContainer,
                    ) {
                        Text(status, Modifier.fillMaxWidth().padding(12.dp), maxLines = 4)
                    }
                if (busy || starting) {
                    LinearProgressIndicator(Modifier.fillMaxWidth())
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Hint(progress.ifEmpty { l("Working…", "Выполняется…") })
                        if (busy)
                            TextButton(onClick = { pause() }) {
                                Text(l("Pause transfer", "Прервать передачу"))
                            }
                    }
                }
                LazyColumn(
                    Modifier.fillMaxSize(),
                    state = list,
                    verticalArrangement = Arrangement.spacedBy(12.dp),
                    contentPadding = PaddingValues(vertical = 12.dp),
                ) {
                    item {
                        Tiles(
                            tabs.mapIndexed { i, label ->
                                Tile(
                                    label,
                                    icons[i],
                                    selected = tab == i,
                                    badge = if (i == 1) offers.size else 0,
                                ) {
                                    tab = i
                                }
                            },
                            columns = 5,
                            pages = true,
                            minWidth = 72,
                        )
                    }
                    if (!connected && tab != 4 && tab != 1)
                        item {
                            Panel(l("Connect a device", "Подключите устройство")) {
                                Text(
                                    l(
                                        "Choose a trusted LAN or an active Tailscale VPN. Keep this app open for incoming transfers.",
                                        "Выберите доверенную локальную сеть или активный VPN Tailscale. Для приёма оставьте приложение открытым.",
                                    )
                                )
                                Button(
                                    onClick = {
                                        tab = 4
                                        refresh()
                                    }
                                ) {
                                    Text(l("Choose network", "Выбрать сеть"))
                                }
                            }
                        }
                    if (connected && (tab == 0 || tab == 3))
                        item {
                            Panel(l("Recipient", "Получатель")) {
                                Tiles(
                                    trusted.map { p ->
                                        Tile(
                                            p.id,
                                            Icons.Rounded.Person,
                                            selected = recipient == p,
                                            enabled = !busy,
                                        ) {
                                            selectPeer(p)
                                        }
                                    },
                                    columns = 2,
                                    minWidth = 146,
                                )
                                if (trusted.isEmpty())
                                    Button(onClick = { tab = 2 }) {
                                        Text(l("Pair device", "Сопрячь устройство"))
                                    }
                            }
                        }
                    when (tab) {
                        0 ->
                            item {
                                Panel(l("Message and files", "Сообщение и файлы")) {
                                    OutlinedTextField(
                                        text,
                                        { if (it.length <= 65536) text = it },
                                        Modifier.fillMaxWidth(),
                                        enabled = !busy,
                                        minLines = 3,
                                        maxLines = 6,
                                        label = { Text(l("Text or link", "Текст или ссылка")) },
                                    )
                                    Tiles(
                                        listOf(
                                            Tile(
                                                l("Files", "Файлы"),
                                                folderGlyph,
                                                badge = files.size,
                                                enabled = !busy,
                                            ) {
                                                pick.launch(arrayOf("*/*"))
                                            },
                                            Tile(l("Photos", "Фото"), photoGlyph, enabled = !busy) {
                                                pick.launch(arrayOf("image/*"))
                                            },
                                            Tile(
                                                l("Paste", "Вставить"),
                                                pasteGlyph,
                                                enabled = !busy,
                                            ) {
                                                val value =
                                                    c.getSystemService(ClipboardManager::class.java)
                                                        .primaryClip
                                                        ?.getItemAt(0)
                                                        ?.text
                                                        ?.toString()
                                                if (value != null && value.length <= 65536)
                                                    text = value
                                            },
                                        ),
                                        actions = true,
                                    )
                                    if (text.isNotEmpty() && !busy)
                                        Toggle(l("As link", "Как ссылку"), links) { links = it }
                                    files.forEach { uri ->
                                        key(uri) {
                                            val display by
                                                produceState<String?>(null, uri) {
                                                    value = displayName(uri)
                                                }
                                            Row(verticalAlignment = Alignment.CenterVertically) {
                                                Text(
                                                    display ?: "…",
                                                    Modifier.weight(1f),
                                                    style = MaterialTheme.typography.bodyMedium,
                                                )
                                                IconButton(
                                                    onClick = { files = files - uri },
                                                    enabled = !busy,
                                                ) {
                                                    Icon(
                                                        Icons.Rounded.Close,
                                                        l("Remove file", "Убрать файл"),
                                                    )
                                                }
                                            }
                                        }
                                    }
                                    if (files.isNotEmpty() || text.isNotEmpty()) {
                                        TextButton(
                                            enabled = !busy,
                                            onClick = {
                                                files = emptyList()
                                                text = ""
                                                links = false
                                            },
                                        ) {
                                            Text(l("Clear", "Очистить"))
                                        }
                                    }
                                    Button(
                                        enabled =
                                            recipient != null &&
                                                !busy &&
                                                (text.isNotEmpty() || files.isNotEmpty()),
                                        modifier = Modifier.fillMaxWidth(),
                                        onClick = {
                                            val p = recipient ?: return@Button
                                            val snapshot = Triple(files, text, links)
                                            confirm =
                                                Confirm(
                                                    l("Send to ", "Отправить на ") + p.id + "?",
                                                    l("Files", "Файлов") +
                                                        " · " +
                                                        files.size +
                                                        "\n" +
                                                        text.take(240) +
                                                        "\n\n" +
                                                        p.fp,
                                                ) {
                                                    if (
                                                        recipient == p &&
                                                            snapshot == Triple(files, text, links)
                                                    )
                                                        send()
                                                }
                                        },
                                    ) {
                                        Text(l("Send", "Отправить"))
                                    }
                                }
                            }
                        1 -> {
                            if (offers.isEmpty() && messages.isEmpty() && downloads.isEmpty())
                                item { Hint(l("No transfers yet", "Передач пока нет")) }
                            items(offers, key = { it.id }) { o ->
                                Panel(o.peer) {
                                    Text(o.name.ifEmpty { o.kind })
                                    Hint("${o.done} / ${o.size} B")
                                    if (!o.accepted)
                                        Row {
                                            Button(onClick = { decide(o, "accept") }) {
                                                Text(l("Accept", "Принять"))
                                            }
                                            TextButton(onClick = { decide(o, "reject") }) {
                                                Text(l("Reject", "Отклонить"))
                                            }
                                        }
                                    else {
                                        if (o.size > 0)
                                            LinearProgressIndicator(
                                                progress = { o.done.toFloat() / o.size },
                                                modifier = Modifier.fillMaxWidth(),
                                            )
                                        TextButton(onClick = { decide(o, "pause") }) {
                                            Text(l("Pause", "Прервать"))
                                        }
                                        TextButton(onClick = { decide(o, "discard") }) {
                                            Text(l("Cancel and discard", "Отменить и удалить"))
                                        }
                                    }
                                }
                            }
                            items(messages) { msg ->
                                Panel(msg.peer) {
                                    SelectionContainer { Text(msg.text, maxLines = 10) }
                                    Row {
                                        TextButton(onClick = { copy(c, msg.text) }) {
                                            Text(l("Copy", "Копировать"))
                                        }
                                        if (msg.link)
                                            TextButton(
                                                onClick = {
                                                    confirm =
                                                        Confirm(
                                                            l("Open link?", "Открыть ссылку?"),
                                                            msg.text,
                                                        ) {
                                                            runCatching {
                                                                    c.startActivity(
                                                                        Intent(
                                                                                Intent.ACTION_VIEW,
                                                                                Uri.parse(msg.text),
                                                                            )
                                                                            .addCategory(
                                                                                Intent
                                                                                    .CATEGORY_BROWSABLE
                                                                            )
                                                                    )
                                                                }
                                                                .onFailure {
                                                                    status =
                                                                        l(
                                                                            "No handler",
                                                                            "Нет приложения",
                                                                        )
                                                                }
                                                        }
                                                }
                                            ) {
                                                Text(l("Open", "Открыть"))
                                            }
                                    }
                                }
                            }
                            items(downloads, key = { it.file.absolutePath }) { d ->
                                Panel(d.name) {
                                    Hint("${d.file.length()} B")
                                    Row {
                                        if (!d.emptyFolder)
                                            Button(
                                                enabled = exporting == null,
                                                onClick = {
                                                    exporting = d
                                                    export.launch(
                                                        safeName(d.name.substringAfterLast('/'))
                                                    )
                                                },
                                            ) {
                                                Text(l("Save as", "Сохранить"))
                                            }
                                        TextButton(
                                            enabled = exporting == null,
                                            onClick = {
                                                confirm =
                                                    Confirm(
                                                        l("Delete private copy?", "Удалить копию?"),
                                                        d.name,
                                                    ) {
                                                        delete(d)
                                                    }
                                            },
                                        ) {
                                            Text(l("Delete", "Удалить"))
                                        }
                                    }
                                }
                            }
                        }
                        2 ->
                            if (connected) {
                                item {
                                    Panel(l("This device", "Это устройство")) {
                                        own?.let { me ->
                                            val bitmap =
                                                remember(me) { qr(me.code()).asImageBitmap() }
                                            Image(
                                                bitmap,
                                                l("Pairing QR", "QR сопряжения"),
                                                Modifier.size(208.dp)
                                                    .align(Alignment.CenterHorizontally),
                                            )
                                            SelectionContainer { Text(me.id + "\n" + me.fp) }
                                            TextButton(onClick = { copy(c, me.code()) }) {
                                                Text(l("Copy code", "Скопировать код"))
                                            }
                                        }
                                        Hint(
                                            l(
                                                "Pair on both devices. Compare both fingerprints in person.",
                                                "Сопрягите оба устройства. Сверьте оба отпечатка лично.",
                                            )
                                        )
                                    }
                                }
                                item {
                                    Panel(l("Pair another device", "Новое устройство")) {
                                        OutlinedTextField(
                                            code,
                                            { if (it.length <= 512) code = it.trim() },
                                            Modifier.fillMaxWidth(),
                                            label = { Text(l("Pairing code", "Код сопряжения")) },
                                            maxLines = 4,
                                        )
                                        if (selected?.vpn == true)
                                            Field(
                                                l(
                                                    "Peer Tailscale IPv4",
                                                    "IPv4 Tailscale получателя",
                                                ),
                                                peerIP,
                                            ) {
                                                peerIP = it.trim()
                                            }
                                        TextButton(
                                            onClick = { qrPick.launch(arrayOf("image/*")) }
                                        ) {
                                            Text(l("Read QR from image", "Прочитать QR с картинки"))
                                        }
                                        val p = parseCode(code, peerIP, selected?.vpn == true)
                                        Button(
                                            enabled = canEdit && p != null,
                                            onClick = {
                                                if (p != null)
                                                    confirm =
                                                        Confirm(
                                                            l(
                                                                "Verify fingerprint",
                                                                "Сверьте отпечаток",
                                                            ),
                                                            p.id + "\n" + p.ip + "\n" + p.fp,
                                                        ) {
                                                            if (connected) pin(p)
                                                        }
                                            },
                                        ) {
                                            Text(l("Review and pair", "Сверить и добавить"))
                                        }
                                        if (selected?.vpn == false)
                                            OutlinedButton(
                                                enabled = !busy,
                                                onClick = { discover() },
                                            ) {
                                                Text(l("Search LAN", "Поиск в LAN"))
                                            }
                                        found.forEach { peer ->
                                            TextButton(onClick = { code = peer.code() }) {
                                                Text(peer.id)
                                            }
                                        }
                                    }
                                }
                                items(trusted) { p ->
                                    Panel(p.id) {
                                        Text(p.fp)
                                        TextButton(
                                            enabled = canEdit,
                                            onClick = {
                                                confirm =
                                                    Confirm(
                                                        l("Forget device?", "Забыть устройство?"),
                                                        p.id,
                                                    ) {
                                                        if (connected) unpin(p)
                                                    }
                                            },
                                        ) {
                                            Text(l("Forget", "Забыть"))
                                        }
                                    }
                                }
                            }
                        3 ->
                            if (connected) {
                                item {
                                    Panel("Drive") {
                                        Hint(
                                            l(
                                                "Read a shared folder. Downloads are verified and kept in the inbox.",
                                                "Чтение общей папки. Загрузки проверяются и сохраняются во входящих.",
                                            )
                                        )
                                        Button(
                                            enabled = recipient != null && !busy,
                                            onClick = { listDrive() },
                                        ) {
                                            Text(l("Browse", "Открыть"))
                                        }
                                    }
                                }
                                items(entries) { e ->
                                    Panel(e.name) {
                                        Hint("${e.size} B")
                                        Button(enabled = !busy, onClick = { get(e) }) {
                                            Text(l("Download", "Скачать"))
                                        }
                                    }
                                }
                            }
                        4 -> {
                            item {
                                Panel(l("Network", "Сеть")) {
                                    if (connected)
                                        Hint(
                                            l(
                                                "Stop to change settings.",
                                                "Остановите приём для изменения настроек.",
                                            )
                                        )
                                    else {
                                        Tiles(
                                            routes.map { r ->
                                                Tile(
                                                    if (r.vpn) "Tailscale" else "LAN",
                                                    if (r.vpn) Icons.Rounded.Lock
                                                    else Icons.Rounded.Home,
                                                    selected = selected == r,
                                                    detail = r.prefix,
                                                    enabled = !starting,
                                                ) {
                                                    selected = r
                                                }
                                            },
                                            columns = 2,
                                            minWidth = 142,
                                        )
                                        TextButton(onClick = { refresh() }) {
                                            Text(l("Refresh", "Обновить"))
                                        }
                                        if (selected?.vpn == true) {
                                            Field(
                                                l("Own stable node ID", "Стабильный ID этого узла"),
                                                self,
                                            ) {
                                                if (!starting) self = it
                                            }
                                            Hint(
                                                l(
                                                    "Use the ID for this Android device from tailshare peers on your desktop.",
                                                    "ID этого Android-устройства виден в tailshare peers на компьютере.",
                                                )
                                            )
                                        } else if (!starting)
                                            Toggle(
                                                l("Advertise in LAN", "Отвечать на поиск в LAN"),
                                                visible,
                                            ) {
                                                visible = it
                                            }
                                        Hint(
                                            l(
                                                "Only use a trusted network. Incoming requests require your consent.",
                                                "Выбирайте только доверенную сеть. Каждый входящий запрос требует подтверждения.",
                                            )
                                        )
                                        Button(
                                            enabled = selected != null && !starting,
                                            onClick = { start() },
                                        ) {
                                            Text(l("Start", "Включить"))
                                        }
                                    }
                                }
                            }
                            if (!connected && !starting)
                                item {
                                    Panel(l("Limits", "Лимиты")) {
                                        Field(l("Inbox MiB", "Входящие, МиБ"), quota) { quota = it }
                                        Field(
                                            l("KiB/s · 0 unlimited", "КиБ/с · 0 без лимита"),
                                            rate,
                                        ) {
                                            rate = it
                                        }
                                        Field(
                                            l("Streams · 0 automatic", "Потоки · 0 автоматически"),
                                            streams,
                                        ) {
                                            streams = it
                                        }
                                        Toggle(l("Battery saver", "Экономия заряда"), eco) {
                                            eco = it
                                        }
                                        Toggle(l("Compression", "Сжатие"), compression) {
                                            compression = it
                                        }
                                        Toggle(
                                            l("Hash before sending", "Хеш до отправки"),
                                            prehash,
                                        ) {
                                            prehash = it
                                        }
                                    }
                                }
                            if (!connected && !starting)
                                item {
                                    Panel(l("Device permissions", "Права устройств")) {
                                        Hint(
                                            l(
                                                "Optional JSON policy. Empty disables additional restrictions. Invalid JSON prevents startup.",
                                                "Необязательная политика JSON. Пустое поле снимает дополнительные ограничения. Ошибка блокирует запуск.",
                                            )
                                        )
                                        OutlinedTextField(
                                            policy,
                                            { if (it.length <= 131072) policy = it },
                                            Modifier.fillMaxWidth(),
                                            minLines = 3,
                                            maxLines = 10,
                                            label = { Text("acl.json") },
                                        )
                                    }
                                }
                            item {
                                Panel(l("Storage", "Хранилище")) {
                                    TextButton(
                                        enabled = canEdit,
                                        onClick = {
                                            confirm =
                                                Confirm(
                                                    l("Clear partials?", "Очистить части?"),
                                                    l(
                                                        "Interrupted files will need to restart.",
                                                        "Прерванные загрузки начнутся заново.",
                                                    ),
                                                ) {
                                                    clearPartials()
                                                }
                                        },
                                    ) {
                                        Text(l("Clear partials", "Очистить части"))
                                    }
                                    Hint("TailShare 1.0.0-dev.3 · © 2026 Bropines · AGPL-3.0-only")
                                    TextButton(
                                        onClick = {
                                            confirm =
                                                Confirm(
                                                    l("Licenses", "Лицензии"),
                                                    c.assets
                                                        .list("")
                                                        .orEmpty()
                                                        .filter { it.endsWith(".txt") }
                                                        .joinToString("\n") {
                                                            c.assets
                                                                .open(it)
                                                                .bufferedReader()
                                                                .use { r -> r.readText() }
                                                        },
                                                ) {}
                                        }
                                    ) {
                                        Text(l("Licenses", "Лицензии"))
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
    confirm?.let { d ->
        AlertDialog(
            onDismissRequest = { confirm = null },
            title = { Text(d.title) },
            text = {
                SelectionContainer {
                    Text(d.detail, Modifier.verticalScroll(rememberScrollState()))
                }
            },
            confirmButton = {
                Button(
                    onClick = {
                        confirm = null
                        d.action()
                    }
                ) {
                    Text(l("Confirm", "Подтвердить"))
                }
            },
            dismissButton = {
                TextButton(onClick = { confirm = null }) { Text(l("Cancel", "Отмена")) }
            },
        )
    }
}
