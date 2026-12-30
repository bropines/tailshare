// SPDX-License-Identifier: AGPL-3.0-only
package io.github.bropines.tailshare

import android.content.ClipData
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Intent
import android.database.MatrixCursor
import android.net.Uri
import android.os.ParcelFileDescriptor
import android.provider.OpenableColumns
import android.webkit.MimeTypeMap
import java.io.File
import java.io.FileNotFoundException

private val completeBin = Regex("[a-f0-9]{32}\\.bin")

internal fun verifiedInboxFile(root: File, path: String): File {
    require(path.isNotBlank() && completeBin.matches(path.substringBefore('/')))
    require(path.split('/').none { it.isEmpty() || it == "." || it == ".." })
    val file = File(root.canonicalFile, path)
    require(file.canonicalFile == file && file.isFile)
    return file
}

private fun mimeOf(filename: String) =
    MimeTypeMap.getSingleton()
        .getMimeTypeFromExtension(filename.substringAfterLast('.', "").lowercase())
        ?: "application/octet-stream"

// Only the exact URI on the chosen SEND intent is granted. The private
// provider never exposes the inbox directory, identity or unfinished files.
class InboxProvider : ContentProvider() {
    companion object {
        const val AUTHORITY = "io.github.bropines.tailshare.inbox"

        fun shareIntent(root: File, file: File, name: String): Intent {
            val relative = file.relativeTo(root).path
            verifiedInboxFile(root, relative)
            val label = safeName(name.substringAfterLast('/'))
            val uri =
                Uri.Builder()
                    .scheme("content")
                    .authority(AUTHORITY)
                    .appendPath(relative)
                    .appendPath(label)
                    .build()
            return Intent(Intent.ACTION_SEND).apply {
                type = mimeOf(label)
                putExtra(Intent.EXTRA_STREAM, uri)
                clipData = ClipData.newRawUri(label, uri)
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
        }
    }

    override fun onCreate() = true

    private fun resolve(uri: Uri): File {
        val paths = uri.pathSegments
        if (uri.authority != AUTHORITY || paths.size != 2) throw FileNotFoundException()
        val root = File(checkNotNull(context).noBackupFilesDir, "tailshare/inbox")
        return try {
            verifiedInboxFile(root, paths[0])
        } catch (_: IllegalArgumentException) {
            throw FileNotFoundException()
        }
    }

    override fun openFile(uri: Uri, mode: String): ParcelFileDescriptor {
        if (mode != "r") throw FileNotFoundException()
        return ParcelFileDescriptor.open(resolve(uri), ParcelFileDescriptor.MODE_READ_ONLY)
    }

    override fun getType(uri: Uri) = mimeOf(uri.lastPathSegment.orEmpty())

    override fun query(
        uri: Uri,
        projection: Array<out String>?,
        selection: String?,
        selectionArgs: Array<out String>?,
        sortOrder: String?,
    ): MatrixCursor {
        val file = resolve(uri)
        val cols = projection ?: arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE)
        return MatrixCursor(cols, 1).apply {
            val row = newRow()
            cols.forEach {
                row.add(
                    when (it) {
                        OpenableColumns.DISPLAY_NAME -> uri.lastPathSegment
                        OpenableColumns.SIZE -> file.length()
                        else -> null
                    }
                )
            }
        }
    }

    override fun insert(uri: Uri, values: ContentValues?): Uri =
        throw UnsupportedOperationException()

    override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int =
        throw UnsupportedOperationException()

    override fun update(
        uri: Uri,
        values: ContentValues?,
        selection: String?,
        selectionArgs: Array<out String>?,
    ): Int = throw UnsupportedOperationException()
}
