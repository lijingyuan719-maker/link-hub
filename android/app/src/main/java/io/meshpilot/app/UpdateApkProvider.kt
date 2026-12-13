package io.meshpilot.app

import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.database.Cursor
import android.database.MatrixCursor
import android.net.Uri
import android.os.ParcelFileDescriptor
import android.provider.OpenableColumns
import java.io.File
import java.io.FileNotFoundException

// 零依赖纯 Android SDK APK 更新包共享 Provider，仅暴露应用私有缓存下的单份已校验更新 APK
class UpdateApkProvider : ContentProvider() {

    companion object {
        fun authority(context: Context): String = "${context.packageName}.updateprovider"
        fun apkUri(context: Context): Uri = Uri.parse("content://${authority(context)}/apk")

        fun getApkFile(context: Context): File {
            val dir = File(context.cacheDir, "updates")
            if (!dir.exists()) dir.mkdirs()
            return File(dir, "Link.apk")
        }
    }

    override fun onCreate(): Boolean = true

    override fun getType(uri: Uri): String = "application/vnd.android.package-archive"

    override fun query(
        uri: Uri,
        projection: Array<out String>?,
        selection: String?,
        selectionArgs: Array<out String>?,
        sortOrder: String?
    ): Cursor? {
        val ctx = context ?: return null
        val apk = getApkFile(ctx)
        val cols = if (projection != null && projection.isNotEmpty()) {
            projection
        } else {
            arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE)
        }
        val cursor = MatrixCursor(cols, 1)
        val row = Array<Any?>(cols.size) { idx ->
            when (cols[idx]) {
                OpenableColumns.DISPLAY_NAME -> "Link.apk"
                OpenableColumns.SIZE -> if (apk.exists()) apk.length() else 0L
                else -> null
            }
        }
        cursor.addRow(row)
        return cursor
    }

    override fun openFile(uri: Uri, mode: String): ParcelFileDescriptor {
        val ctx = context ?: throw FileNotFoundException("Context 不可用")
        if (uri.path != "/apk") {
            throw FileNotFoundException("不支持的更新包 URI: $uri")
        }
        val apk = getApkFile(ctx)
        if (!apk.exists() || apk.length() <= 0L) {
            throw FileNotFoundException("更新 APK 文件不存在或为空")
        }
        return ParcelFileDescriptor.open(apk, ParcelFileDescriptor.MODE_READ_ONLY)
    }

    override fun insert(uri: Uri, values: ContentValues?): Uri? = null
    override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int = 0
    override fun update(uri: Uri, values: ContentValues?, selection: String?, selectionArgs: Array<out String>?): Int = 0
}
