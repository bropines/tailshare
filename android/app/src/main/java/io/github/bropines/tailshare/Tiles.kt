// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsPressedAsState
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathBuilder
import androidx.compose.ui.graphics.vector.path
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp

internal class Tile(
    val title: String,
    val icon: ImageVector,
    val selected: Boolean = false,
    val detail: String? = null,
    val badge: Int = 0,
    val enabled: Boolean = true,
    val click: () -> Unit,
)

@Composable
internal fun Tiles(
    cells: List<Tile>,
    columns: Int = 3,
    pages: Boolean = false,
    actions: Boolean = false,
    minWidth: Int = 84,
) {
    if (cells.isEmpty()) return
    BoxWithConstraints(Modifier.fillMaxWidth()) {
        val scale = LocalDensity.current.fontScale.coerceAtLeast(1f)
        val fit = (maxWidth.value / (minWidth * scale)).toInt().coerceIn(1, columns)
        val count = if (pages && fit == 4 && cells.size == 5) 3 else fit
        val gap = if (pages) 8.dp else 5.dp
        Column(
            if (actions) Modifier else Modifier.selectableGroup(),
            verticalArrangement = Arrangement.spacedBy(gap),
        ) {
            cells.chunked(count).forEach { group ->
                Row(
                    Modifier.fillMaxWidth().height(IntrinsicSize.Min),
                    horizontalArrangement = Arrangement.spacedBy(gap),
                ) {
                    group.forEach { cell ->
                        TileButton(cell, pages, actions, Modifier.weight(1f).fillMaxHeight())
                    }
                }
            }
        }
    }
}

@Composable
private fun TileButton(tile: Tile, page: Boolean, action: Boolean, modifier: Modifier) {
    val colors = MaterialTheme.colorScheme
    val source = remember { MutableInteractionSource() }
    val down by source.collectIsPressedAsState()
    val scale by animateFloatAsState(if (down) 0.96f else 1f, label = "press")
    val bg by
        animateColorAsState(
            when {
                page && tile.selected -> colors.secondaryContainer
                tile.selected -> colors.primaryContainer
                page -> colors.surfaceContainer
                else -> colors.surfaceContainerHigh
            },
            label = "selection",
        )
    val fg =
        when {
            page && tile.selected -> colors.onSecondaryContainer
            tile.selected -> colors.onPrimaryContainer
            else -> colors.onSurfaceVariant
        }
    val frame =
        modifier
            .graphicsLayer {
                scaleX = scale
                scaleY = scale
                alpha = if (tile.enabled) 1f else 0.45f
            }
            .semantics {
                role = if (page) Role.Tab else if (action) Role.Button else Role.RadioButton
            }
    val shape = if (page) MaterialTheme.shapes.large else MaterialTheme.shapes.medium
    val content: @Composable () -> Unit = {
        Column(
            Modifier.heightIn(min = if (page) 66.dp else 72.dp)
                .padding(horizontal = 5.dp, vertical = 9.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(4.dp, Alignment.CenterVertically),
        ) {
            BadgedBox(
                badge = {
                    if (tile.badge > 0)
                        Badge { Text(if (tile.badge > 99) "99+" else tile.badge.toString()) }
                }
            ) {
                Icon(
                    tile.icon,
                    null,
                    Modifier.size(22.dp),
                    tint = if (tile.selected) fg else colors.primary,
                )
            }
            Text(
                tile.title,
                style = MaterialTheme.typography.labelLarge,
                textAlign = TextAlign.Center,
            )
            tile.detail?.let {
                Text(it, style = MaterialTheme.typography.bodySmall, textAlign = TextAlign.Center)
            }
        }
    }
    if (action) {
        Surface(
            onClick = tile.click,
            modifier = frame,
            enabled = tile.enabled,
            shape = shape,
            color = bg,
            contentColor = fg,
            interactionSource = source,
            content = content,
        )
    } else {
        Surface(
            selected = tile.selected,
            onClick = tile.click,
            modifier = frame,
            enabled = tile.enabled,
            shape = shape,
            color = bg,
            contentColor = fg,
            interactionSource = source,
            content = content,
        )
    }
}

private fun glyph(name: String, draw: PathBuilder.() -> Unit): ImageVector =
    ImageVector.Builder(name, 24.dp, 24.dp, 24f, 24f)
        .apply {
            path(
                stroke = SolidColor(Color.Black),
                strokeLineWidth = 1.8f,
                strokeLineJoin = StrokeJoin.Round,
                strokeLineCap = StrokeCap.Round,
                pathBuilder = draw,
            )
        }
        .build()

internal val photoGlyph =
    glyph("Photos") {
        moveTo(5f, 3f)
        horizontalLineTo(19f)
        quadTo(21f, 3f, 21f, 5f)
        verticalLineTo(19f)
        quadTo(21f, 21f, 19f, 21f)
        horizontalLineTo(5f)
        quadTo(3f, 21f, 3f, 19f)
        verticalLineTo(5f)
        quadTo(3f, 3f, 5f, 3f)
        close()
        moveTo(3f, 17f)
        lineTo(8f, 12f)
        lineTo(12f, 16f)
        lineTo(17f, 10f)
        lineTo(21f, 14f)
        moveTo(8f, 8f)
        lineTo(8.6f, 8f)
    }

internal val folderGlyph =
    glyph("Files") {
        moveTo(3f, 7f)
        quadTo(3f, 5f, 5f, 5f)
        horizontalLineTo(10f)
        lineTo(12f, 7f)
        horizontalLineTo(19f)
        quadTo(21f, 7f, 21f, 9f)
        verticalLineTo(17f)
        quadTo(21f, 19f, 19f, 19f)
        horizontalLineTo(5f)
        quadTo(3f, 19f, 3f, 17f)
        close()
        moveTo(3f, 10f)
        horizontalLineTo(21f)
    }

internal val pasteGlyph =
    glyph("Paste") {
        moveTo(8f, 5f)
        horizontalLineTo(5f)
        verticalLineTo(21f)
        horizontalLineTo(19f)
        verticalLineTo(5f)
        horizontalLineTo(16f)
        moveTo(8f, 3f)
        horizontalLineTo(16f)
        verticalLineTo(7f)
        horizontalLineTo(8f)
        close()
        moveTo(9f, 12f)
        horizontalLineTo(15f)
        moveTo(9f, 16f)
        horizontalLineTo(13f)
    }

internal val driveGlyph =
    glyph("Drive") {
        moveTo(3f, 13f)
        lineTo(6f, 5f)
        horizontalLineTo(18f)
        lineTo(21f, 13f)
        verticalLineTo(19f)
        horizontalLineTo(3f)
        close()
        moveTo(3f, 13f)
        horizontalLineTo(21f)
        moveTo(7f, 16f)
        horizontalLineTo(8f)
        moveTo(11f, 16f)
        horizontalLineTo(12f)
    }
