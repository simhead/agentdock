package com.example.agentdock

import android.app.Notification
import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import android.os.Build
import android.service.notification.StatusBarNotification
import android.util.Log
import org.json.JSONArray
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit

internal object NotificationHistory {
    private const val MAX_PREVIEWS = 200
    private val retention = TimeUnit.DAYS.toMillis(7)
    private val worker = ThreadPoolExecutor(
        1, 1, 0L, TimeUnit.MILLISECONDS, ArrayBlockingQueue(64), ThreadPoolExecutor.DiscardOldestPolicy(),
    )
    private var store: Store? = null

    private fun database(context: Context): SQLiteDatabase {
        val db = store ?: Store(context.applicationContext).also { store = it }
        return db.writableDatabase
    }

    @Synchronized
    fun sources(context: Context): Set<String> =
        database(context).rawQuery("SELECT package_name FROM sources", null).use { cursor ->
            buildSet { while (cursor.moveToNext()) add(cursor.getString(0)) }
        }

    @Synchronized
    fun setSources(context: Context, allowed: Set<String>) {
        val existing = sources(context)
        val db = database(context)
        db.transaction {
            for (pkg in existing - allowed) {
                delete("sources", "package_name = ?", arrayOf(pkg))
                delete("previews", "package_name = ?", arrayOf(pkg))
            }
            val now = System.currentTimeMillis()
            for (pkg in allowed - existing) {
                insertOrThrow("sources", null, ContentValues().apply {
                    put("package_name", pkg)
                    put("enabled_at", now)
                })
            }
            prune(now)
        }
    }

    @Synchronized
    fun retainSources(context: Context, allowed: Set<String>) {
        if (context.getDatabasePath("notification-history.db").exists()) {
            setSources(context, sources(context).intersect(allowed))
        }
    }

    @Synchronized
    fun clear(context: Context) {
        database(context).transaction {
            delete("previews", null, null)
            // Ignore older messages Android may include in future MessagingStyle updates.
            execSQL("UPDATE sources SET enabled_at = ?", arrayOf(System.currentTimeMillis()))
        }
    }

    fun capture(context: Context, item: StatusBarNotification) {
        val pkg = item.packageName
        if (!item.isShareablePreview() || pkg !in NotificationSources.allowed(context)) return
        val app = context.applicationContext
        val receivedAt = System.currentTimeMillis()
        worker.execute {
            runCatching { save(app, item, receivedAt) }
                .onFailure { Log.w("AgentDockHistory", "Could not save a notification preview") }
        }
    }

    fun pruneAsync(context: Context) {
        val app = context.applicationContext
        worker.execute {
            runCatching { prune(app) }
                .onFailure { Log.w("AgentDockHistory", "Could not prune notification history") }
        }
    }

    @Synchronized
    private fun prune(context: Context) {
        if (context.getDatabasePath("notification-history.db").exists()) {
            database(context).prune(System.currentTimeMillis())
        }
    }

    @Synchronized
    private fun save(context: Context, item: StatusBarNotification, receivedAt: Long) {
        if (!DockNotificationListener.hasAccess(context) || item.packageName !in NotificationSources.allowed(context)) return
        if (!context.getDatabasePath("notification-history.db").exists()) return
        val db = database(context)
        val enabledAt = db.enabledAt(item.packageName) ?: return
        if (receivedAt <= enabledAt) return
        val now = System.currentTimeMillis()
        val previews = item.historyPreviews()
        db.transaction {
            for (itemPreview in previews) {
                if (itemPreview.postedAt <= enabledAt || itemPreview.postedAt <= now - retention ||
                    itemPreview.postedAt > receivedAt
                ) continue
                insertWithOnConflict("previews", null, ContentValues().apply {
                    put("package_name", itemPreview.pkg)
                    put("notification_key", item.key)
                    put("posted_at", itemPreview.postedAt)
                    put("title", itemPreview.title)
                    put("body", itemPreview.text)
                    put("conversation", itemPreview.conversation)
                }, SQLiteDatabase.CONFLICT_IGNORE)
            }
            prune(now)
        }
    }

    @Synchronized
    fun read(context: Context, pkg: String, limit: Int): JSONArray? {
        if (!context.getDatabasePath("notification-history.db").exists()) return null
        val db = database(context)
        if (db.enabledAt(pkg) == null) return null
        db.prune(System.currentTimeMillis())
        return JSONArray().apply {
            db.query("previews", arrayOf("posted_at", "title", "body", "conversation"),
                "package_name = ?", arrayOf(pkg), null, null, "posted_at DESC, id DESC", limit.toString()).use { cursor ->
                while (cursor.moveToNext()) {
                    put(DockPreview(pkg, cursor.getLong(0), cursor.getString(1), cursor.getString(2), cursor.getString(3)).json())
                }
            }
        }
    }

    private fun StatusBarNotification.historyPreviews(): List<DockPreview> {
        val extras = notification.extras
        val heading = extras.getCharSequence(Notification.EXTRA_TITLE)?.toString().orEmpty().take(120)
        val conversation = extras.getCharSequence(Notification.EXTRA_CONVERSATION_TITLE)?.toString().orEmpty().take(120)
        if (Build.VERSION.SDK_INT >= 30) {
            @Suppress("DEPRECATION")
            val bundles = extras.getParcelableArray(Notification.EXTRA_MESSAGES)
            if (!bundles.isNullOrEmpty()) {
                return Notification.MessagingStyle.Message.getMessagesFromBundleArray(bundles)
                    .takeLast(10)
                    .mapNotNull { message ->
                        val text = message.text?.toString().orEmpty().take(400)
                        val title = message.senderPerson?.name?.toString()?.take(120) ?: heading
                        if (text.isBlank() || message.timestamp <= 0) null
                        else DockPreview(packageName, message.timestamp, title, text, conversation.ifBlank { heading })
                    }
            }
        }
        return listOfNotNull(preview())
    }

    private fun SQLiteDatabase.enabledAt(pkg: String): Long? =
        rawQuery("SELECT enabled_at FROM sources WHERE package_name = ?", arrayOf(pkg)).use { cursor ->
            if (cursor.moveToFirst()) cursor.getLong(0) else null
        }

    private fun SQLiteDatabase.prune(now: Long) {
        delete("previews", "posted_at <= ?", arrayOf((now - retention).toString()))
        execSQL("DELETE FROM previews WHERE id IN (SELECT id FROM previews ORDER BY posted_at DESC, id DESC LIMIT -1 OFFSET ?)",
            arrayOf(MAX_PREVIEWS))
    }

    private inline fun SQLiteDatabase.transaction(block: SQLiteDatabase.() -> Unit) {
        beginTransaction()
        try {
            block()
            setTransactionSuccessful()
        } finally {
            endTransaction()
        }
    }

    private class Store(context: Context) : SQLiteOpenHelper(context, "notification-history.db", null, 1) {
        override fun onCreate(db: SQLiteDatabase) {
            db.execSQL("CREATE TABLE sources (package_name TEXT PRIMARY KEY, enabled_at INTEGER NOT NULL)")
            db.execSQL("""CREATE TABLE previews (
                id INTEGER PRIMARY KEY, package_name TEXT NOT NULL, notification_key TEXT NOT NULL,
                posted_at INTEGER NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL, conversation TEXT NOT NULL,
                UNIQUE(package_name, notification_key, posted_at, title, body, conversation))""")
        }

        override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) =
            error("No notification history database migration from $oldVersion to $newVersion")
    }
}
