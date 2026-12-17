package com.example.agentdock

import android.app.Notification
import android.app.NotificationManager
import android.content.ComponentName
import android.content.Context
import android.service.notification.NotificationListenerService
import com.example.androidmcpgateway.DockNotificationListener as InstalledNotificationListener
import org.json.JSONArray
import org.json.JSONObject

internal object NotificationSources {
    private const val PREFS = "notification_sources"
    private const val ALLOWED = "allowed_packages"
    private val packageId = Regex("""[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)+""")

    fun isPackageId(value: String): Boolean = value.length <= 200 && packageId.matches(value)

    fun allowed(context: Context): Set<String> =
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getStringSet(ALLOWED, emptySet()).orEmpty()

    fun save(context: Context, value: Set<String>) {
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit().putStringSet(ALLOWED, value).apply()
    }
}

open class DockNotificationListener : NotificationListenerService() {
    override fun onListenerConnected() {
        connected = this
    }

    override fun onListenerDisconnected() {
        if (connected === this) connected = null
    }

    override fun onDestroy() {
        if (connected === this) connected = null
        super.onDestroy()
    }

    companion object {
        @Volatile
        private var connected: DockNotificationListener? = null

        internal fun component(context: Context) = ComponentName(context, InstalledNotificationListener::class.java)

        internal fun read(context: Context, pkg: String, limit: Int): JSONObject {
            if (!NotificationSources.isPackageId(pkg) || limit !in 1..10) {
                return failure("invalid_notification_query")
            }
            if (pkg !in NotificationSources.allowed(context)) return failure("notification_source_not_allowed")
            val manager = context.getSystemService(NotificationManager::class.java)
            val service = component(context)
            if (!manager.isNotificationListenerAccessGranted(service)) return failure("notification_access_required")

            val listener = connected ?: return failure("notification_listener_unavailable")
            val active = listener.activeNotifications ?: return failure("notification_listener_unavailable")
            val previews = JSONArray()
            active.asSequence()
                .filter {
                    it.packageName == pkg && !it.isOngoing &&
                        it.notification.visibility != Notification.VISIBILITY_SECRET &&
                        it.notification.flags and Notification.FLAG_GROUP_SUMMARY == 0
                }
                .sortedByDescending { it.postTime }
                .mapNotNull { item ->
                    val extras = item.notification.extras
                    val title = extras.getCharSequence(Notification.EXTRA_TITLE)?.toString().orEmpty().take(120)
                    val body = (extras.getCharSequence(Notification.EXTRA_BIG_TEXT)
                        ?: extras.getCharSequence(Notification.EXTRA_TEXT))?.toString().orEmpty().take(400)
                    if (title.isBlank() && body.isBlank()) null else JSONObject()
                        .put("package", pkg)
                        .put("posted_at_ms", item.postTime)
                        .put("title", title)
                        .put("text", body)
                }
                .take(limit)
                .forEach { previews.put(it) }
            if (pkg !in NotificationSources.allowed(context)) return failure("notification_source_not_allowed")
            if (connected !== listener || !manager.isNotificationListenerAccessGranted(service)) {
                return failure("notification_listener_unavailable")
            }
            return JSONObject().put("notifications", previews)
        }

        private fun failure(code: String) = JSONObject().put("error", code)
    }
}
