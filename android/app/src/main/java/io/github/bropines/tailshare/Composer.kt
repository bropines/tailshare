// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import android.content.ClipboardManager
import android.net.Uri
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts.*
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.Send
import androidx.compose.material.icons.rounded.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp

@Composable
internal fun Model.Header() {
    val colors = MaterialTheme.colorScheme
    Row(
        Modifier.fillMaxWidth().padding(vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Image(painterResource(R.drawable.ic_app), null, Modifier.size(38.dp))
        Column(Modifier.weight(1f).padding(start = 10.dp)) {
            Text("TailShare", style = MaterialTheme.typography.titleLarge)
            Text(
                own?.ip ?: l("Offline", "Не подключено"),
                style = MaterialTheme.typography.bodySmall,
                color = if (connected) colors.primary else colors.onSurfaceVariant,
            )
        }
        IconToggleButton(checked = tab == 3, onCheckedChange = { tab = if (it) 3 else 0 }) {
            Icon(driveGlyph, "Drive")
        }
        IconToggleButton(checked = tab == 4, onCheckedChange = { tab = if (it) 4 else 0 }) {
            Icon(Icons.Rounded.Settings, l("Setup", "Сеть"))
        }
    }
    Surface(shape = MaterialTheme.shapes.large, color = colors.surfaceContainer) {
        Row(
            Modifier.fillMaxWidth().selectableGroup().padding(4.dp).height(IntrinsicSize.Min),
            horizontalArrangement = Arrangement.spacedBy(3.dp),
        ) {
            listOf(l("Send", "Обмен"), l("Inbox", "Приём"), l("Devices", "Связи")).forEachIndexed {
                i,
                title ->
                Surface(
                    selected = tab == i,
                    onClick = { tab = i },
                    shape = MaterialTheme.shapes.medium,
                    color = if (tab == i) colors.primaryContainer else colors.surfaceContainer,
                    contentColor =
                        if (tab == i) colors.onPrimaryContainer else colors.onSurfaceVariant,
                    modifier = Modifier.weight(1f).fillMaxHeight(),
                ) {
                    Row(
                        Modifier.heightIn(min = 44.dp).padding(horizontal = 3.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.Center,
                    ) {
                        Text(title, style = MaterialTheme.typography.labelLarge)
                        if (i == 1 && offers.isNotEmpty()) {
                            Spacer(Modifier.width(4.dp))
                            Badge { Text(offers.size.toString()) }
                        }
                    }
                }
            }
        }
    }
}

@Composable
internal fun Model.SendBar(pickPeer: () -> Unit, review: () -> Unit, network: () -> Unit) {
    val peer = recipient
    val hasContent = files.isNotEmpty() || text.isNotEmpty()
    val label =
        when {
            !connected -> l("Choose network", "Выбрать сеть")
            trusted.isEmpty() -> l("Pair device", "Сопрячь устройство")
            peer == null -> l("Choose recipient", "Выбрать получателя")
            else -> l("Send", "Отправить") + " · " + peer.id
        }
    Button(
        onClick = {
            when {
                !connected -> network()
                trusted.isEmpty() -> tab = 2
                peer == null -> pickPeer()
                else -> review()
            }
        },
        enabled =
            !busy &&
                !starting &&
                (peer == null || (hasContent && (!links || text.toByteArray().size <= 16384))),
        modifier = Modifier.fillMaxWidth().heightIn(min = 52.dp),
        shape = MaterialTheme.shapes.large,
    ) {
        Icon(
            if (!connected) Icons.Rounded.Settings
            else if (peer == null) Icons.Rounded.Person else Icons.AutoMirrored.Rounded.Send,
            null,
            Modifier.size(20.dp),
        )
        Spacer(Modifier.width(8.dp))
        Text(label, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun Model.PeerSheet(close: () -> Unit) {
    ModalBottomSheet(onDismissRequest = close) {
        Text(
            l("Choose recipient", "Выбрать получателя"),
            style = MaterialTheme.typography.titleLarge,
            modifier = Modifier.padding(horizontal = 20.dp),
        )
        LazyColumn(
            Modifier.fillMaxWidth().weight(1f, fill = false),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            items(trusted, key = { it.id }) { p ->
                Surface(
                    onClick = {
                        selectPeer(p)
                        close()
                    },
                    enabled = !busy,
                    shape = MaterialTheme.shapes.medium,
                    color = MaterialTheme.colorScheme.surfaceContainerHigh,
                ) {
                    ListItem(
                        headlineContent = { Text(p.id) },
                        supportingContent = { Text(p.fp.take(12) + "…") },
                        leadingContent = { Icon(Icons.Rounded.Person, null) },
                        trailingContent = { if (p == recipient) Icon(Icons.Rounded.Check, null) },
                        colors =
                            ListItemDefaults.colors(
                                containerColor = MaterialTheme.colorScheme.surfaceContainerHigh
                            ),
                    )
                }
            }
            item {
                TextButton(
                    onClick = {
                        close()
                        tab = 2
                    }
                ) {
                    Text(l("Pair another device", "Сопрячь ещё одно устройство"))
                }
            }
        }
    }
}

@Composable
internal fun Model.Composer(pickPeer: () -> Unit) {
    val context = LocalContext.current
    val colors = MaterialTheme.colorScheme
    var extra by remember { mutableStateOf(false) }
    fun append(input: List<Uri>) {
        if (input.isEmpty() || busy) return
        val merged = (files + input).distinct()
        if (merged.size > 32 || input.any { !acceptableContent(it) }) {
            status = l("Select up to 32 documents", "Можно добавить до 32 документов")
            return
        }
        status = ""
        files = merged
    }
    val picker = rememberLauncherForActivityResult(OpenMultipleDocuments(), ::append)
    val media = rememberLauncherForActivityResult(PickMultipleVisualMedia(32), ::append)
    val open: (Array<String>) -> Unit = { types ->
        runCatching { picker.launch(types) }
            .onFailure {
                status = l("No document picker installed", "Нет приложения для выбора файлов")
            }
    }
    Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        if (connected && trusted.isNotEmpty()) {
            Surface(
                onClick = pickPeer,
                enabled = !busy,
                shape = MaterialTheme.shapes.large,
                color = colors.surfaceContainer,
            ) {
                Row(
                    Modifier.fillMaxWidth().padding(16.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Icon(Icons.Rounded.Person, null, tint = colors.primary)
                    Column(Modifier.weight(1f)) {
                        Text(
                            l("To", "Кому"),
                            style = MaterialTheme.typography.labelMedium,
                            color = colors.onSurfaceVariant,
                        )
                        Text(
                            recipient?.id ?: l("Choose recipient", "Выбрать получателя"),
                            style = MaterialTheme.typography.titleMedium,
                        )
                    }
                    Icon(Icons.Rounded.ArrowDropDown, null)
                }
            }
        }
        Surface(color = colors.surfaceContainer, shape = MaterialTheme.shapes.large) {
            Column(Modifier.fillMaxWidth().padding(12.dp)) {
                TextField(
                    text,
                    {
                        if (
                            it.length <= 65536 &&
                                it.toByteArray().size <= 65536 &&
                                !it.contains('\u0000')
                        ) {
                            text = it
                            if (it.isEmpty()) links = false
                        } else
                            status =
                                l("Text must fit in 64 KiB", "Текст должен помещаться в 64 КиБ")
                    },
                    Modifier.fillMaxWidth(),
                    enabled = !busy,
                    isError = links && text.toByteArray().size > 16384,
                    placeholder = { Text(l("Message or link", "Сообщение или ссылка")) },
                    minLines = 3,
                    maxLines = 6,
                    colors =
                        TextFieldDefaults.colors(
                            focusedContainerColor = colors.surfaceContainer,
                            unfocusedContainerColor = colors.surfaceContainer,
                            focusedIndicatorColor = colors.primary,
                            unfocusedIndicatorColor = colors.outlineVariant,
                        ),
                )
                if (links && text.toByteArray().size > 16384) {
                    Text(
                        l(
                            "Link limit is 16 KiB. Send as text instead.",
                            "Ссылка длиннее 16 КиБ. Отправьте её как текст.",
                        ),
                        color = colors.error,
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                    TextButton(
                        onClick = {
                            val value =
                                context
                                    .getSystemService(ClipboardManager::class.java)
                                    .primaryClip
                                    ?.getItemAt(0)
                                    ?.text
                                    ?.toString()
                            if (
                                !value.isNullOrEmpty() &&
                                    value.length <= 65536 &&
                                    (text + value).toByteArray().size <= 65536 &&
                                    !value.contains('\u0000')
                            ) {
                                if (text.isEmpty()) links = singleWebLink(value)
                                text += value
                            } else
                                status =
                                    l(
                                        "No suitable text in clipboard",
                                        "В буфере нет подходящего текста",
                                    )
                        },
                        enabled = !busy,
                    ) {
                        Icon(pasteGlyph, null, Modifier.size(17.dp))
                        Spacer(Modifier.width(6.dp))
                        Text(l("Paste", "Вставить"))
                    }
                    Spacer(Modifier.weight(1f))
                    if (text.isNotEmpty()) {
                        FilterChip(
                            selected = links,
                            onClick = { links = !links },
                            enabled = !busy,
                            label = { Text(l("As link", "Как ссылку")) },
                        )
                        IconButton(
                            onClick = {
                                text = ""
                                links = false
                            },
                            enabled = !busy,
                        ) {
                            Icon(Icons.Rounded.Close, l("Clear text", "Очистить текст"))
                        }
                    }
                }
            }
        }
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
            Text(
                l("Attachments", "Вложения"),
                style = MaterialTheme.typography.titleMedium,
                modifier = Modifier.weight(1f),
            )
            Text(
                "${files.size} / 32",
                style = MaterialTheme.typography.labelLarge,
                color = colors.onSurfaceVariant,
            )
        }
        Tiles(
            listOf(
                Tile(l("Files", "Файлы"), folderGlyph, enabled = !busy) { open(arrayOf("*/*")) },
                Tile(l("Gallery", "Галерея"), photoGlyph, enabled = !busy) {
                    runCatching {
                            media.launch(PickVisualMediaRequest(PickVisualMedia.ImageAndVideo))
                        }
                        .onFailure { open(arrayOf("image/*", "video/*")) }
                },
                Tile(l("Audio", "Аудио"), audioGlyph, enabled = !busy) { open(arrayOf("audio/*")) },
                Tile(l("More", "Ещё"), Icons.Rounded.MoreVert, enabled = !busy) { extra = true },
            ),
            columns = 4,
            minWidth = 74,
            actions = true,
        )
        Box(Modifier.align(Alignment.End)) {
            DropdownMenu(expanded = extra, onDismissRequest = { extra = false }) {
                listOf(
                        l("Photos", "Фото") to arrayOf("image/*"),
                        l("Videos", "Видео") to arrayOf("video/*"),
                        l("Documents", "Документы") to
                            arrayOf(
                                "application/pdf",
                                "text/*",
                                "application/msword",
                                "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
                            ),
                        l("Archives", "Архивы") to
                            arrayOf(
                                "application/zip",
                                "application/x-7z-compressed",
                                "application/gzip",
                                "application/vnd.rar",
                            ),
                        l("Contacts & calendars", "Контакты и календари") to
                            arrayOf("text/vcard", "text/x-vcard", "text/calendar"),
                    )
                    .forEach { (name, types) ->
                        DropdownMenuItem(
                            text = { Text(name) },
                            onClick = {
                                extra = false
                                open(types)
                            },
                        )
                    }
            }
        }
        files.forEach { uri ->
            key(uri) {
                val name by produceState<String?>(null, uri) { value = displayName(uri) }
                Surface(color = colors.surfaceContainer, shape = MaterialTheme.shapes.medium) {
                    Row(
                        Modifier.fillMaxWidth().padding(start = 14.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Icon(
                            folderGlyph,
                            null,
                            tint = colors.primary,
                            modifier = Modifier.size(20.dp),
                        )
                        Text(
                            name ?: "…",
                            Modifier.weight(1f),
                            style = MaterialTheme.typography.bodyMedium,
                        )
                        IconButton(onClick = { files = files - uri }, enabled = !busy) {
                            Icon(Icons.Rounded.Close, l("Remove attachment", "Убрать вложение"))
                        }
                    }
                }
            }
        }
    }
}
