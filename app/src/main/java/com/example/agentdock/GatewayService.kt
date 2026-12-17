package com.example.agentdock

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Intent
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.util.Base64
import android.util.Log
import org.json.JSONObject
import java.io.File
import java.security.SecureRandom
import java.util.concurrent.Executors

class GatewayService : Service() {
    private val executor = Executors.newSingleThreadExecutor()
    private val processLock = Any()
    private var child: Process? = null
    private var stopping = false
    private var started = false

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (started) return START_NOT_STICKY
        started = true
        startForeground(1, foregroundNotification())
        current = GatewayState(R.string.gateway_starting)
        val paired = intent?.action == ACTION_START_PAIRED_FUNNEL
        val publicMode = paired || intent?.action == ACTION_START_FUNNEL
        executor.execute { runGateway(publicMode, paired) }
        return START_NOT_STICKY
    }

    private fun runGateway(publicMode: Boolean, paired: Boolean) {
        val bytes = ByteArray(32).also { SecureRandom().nextBytes(it) }
        val token = Base64.encodeToString(bytes, Base64.URL_SAFE or Base64.NO_WRAP or Base64.NO_PADDING)
        var process: Process? = null
        var funnelStatus: File? = null
        var pairingFile: File? = null
        try {
            val binary = File(applicationInfo.nativeLibraryDir, "libandroid_mcp_gateway.so")
            val builder = ProcessBuilder(binary.absolutePath)
                .redirectError(File(cacheDir, "gateway-stderr.log"))
            builder.environment()["ANDROID_MCP_LOCAL_TOKEN"] = token
            if (publicMode) {
                val statusFile = File.createTempFile("funnel-status-", ".json", cacheDir)
                funnelStatus = statusFile
                val configFile = if (paired) {
                    pairingFile = File(statusFile.absolutePath + ".pair")
                    FunnelSettings.preparePairedConfig(this)
                } else {
                    FunnelSettings.config(this)
                }
                builder.environment().apply {
                    // Some Android versions launch the gateway without a writable default log directory.
                    put("TS_LOGS_DIR", cacheDir.absolutePath)
                    put("AGENTDOCK_FUNNEL_CONFIG", configFile.absolutePath)
                    put("AGENTDOCK_FUNNEL_STATE_DIR", File(filesDir, "tailscale").absolutePath)
                    put("AGENTDOCK_FUNNEL_STATUS", statusFile.absolutePath)
                }
            }
            process = builder.start()
            synchronized(processLock) {
                if (stopping) return
                child = process
            }
            serveBridge(process, token, funnelStatus, pairingFile)
        } catch (e: Exception) {
            Log.w(TAG, "Gateway process failed (${e.javaClass.simpleName})")
        } finally {
            val failure = FunnelSettings.readStatus(funnelStatus)?.takeIf { it.phase == "failed" }
            process?.destroy()
            funnelStatus?.delete()
            pairingFile?.delete()
            synchronized(processLock) {
                child = null
                if (!stopping) {
                    current = GatewayState(R.string.gateway_failed, funnelFailure = failure)
                    stopSelf()
                }
            }
        }
    }

    private fun serveBridge(process: Process, token: String, funnelStatus: File?, pairingFile: File?) {
        process.inputStream.bufferedReader(Charsets.UTF_8).use { input ->
            process.outputStream.bufferedWriter(Charsets.UTF_8).use { output ->
                while (true) {
                    val line = input.readLine() ?: return
                    val request = JSONObject(line)
                    when (request.getString("action")) {
                        "ready" -> synchronized(processLock) {
                            if (!stopping) current = GatewayState(R.string.gateway_ready, token, funnelStatus, pairingFile)
                        }
                        "phone_status" -> writeReply(output, "status_unavailable") {
                            JSONObject().put("status", readPhoneStatus(this))
                        }
                        "phone_notifications" -> writeReply(output, "notification_listener_unavailable") {
                            DockNotificationListener.read(this, request.getString("package"), request.getInt("limit"))
                        }
                        "phone_notification_history" -> writeReply(output, "notification_history_unavailable") {
                            DockNotificationListener.readHistory(this, request.getString("package"), request.getInt("limit"))
                        }
                        else -> throw IllegalArgumentException("Unsupported local bridge action")
                    }
                }
            }
        }
    }

    private fun writeReply(output: java.io.BufferedWriter, error: String, produce: () -> JSONObject) {
        val response = try {
            produce()
        } catch (e: RuntimeException) {
            Log.w(TAG, "Bridge request failed (${e.javaClass.simpleName})")
            JSONObject().put("error", error)
        }
        output.write(response.toString())
        output.newLine()
        output.flush()
    }

    private fun foregroundNotification(): Notification {
        val notifications = getSystemService(NotificationManager::class.java)
        notifications.createNotificationChannel(
            NotificationChannel(CHANNEL, getString(R.string.gateway_channel), NotificationManager.IMPORTANCE_LOW),
        )
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE,
        )
        return Notification.Builder(this, CHANNEL)
            .setSmallIcon(android.R.drawable.stat_notify_sync_noanim)
            .setContentTitle(getString(R.string.app_name))
            .setContentText(getString(R.string.gateway_notification))
            .setContentIntent(open)
            .setOngoing(true)
            .build()
    }

    override fun onDestroy() {
        synchronized(processLock) {
            stopping = true
            child?.let { process ->
                runCatching { process.outputStream.close() }
                Handler(Looper.getMainLooper()).postDelayed({ process.destroy() }, 2500)
            }
            if (current.message != R.string.gateway_failed) {
                current = GatewayState(R.string.gateway_stopped)
            }
        }
        executor.shutdownNow()
        super.onDestroy()
    }

    internal data class GatewayState(
        val message: Int,
        val token: String? = null,
        val funnelStatus: File? = null,
        val pairingFile: File? = null,
        val funnelFailure: FunnelSettings.Status? = null,
    )

    companion object {
        internal const val ACTION_START_PAIRED_FUNNEL = "com.example.androidmcpgateway.START_PAIRED_FUNNEL"
        internal const val ACTION_START_FUNNEL = "com.example.androidmcpgateway.START_FUNNEL"
        private const val TAG = "AndroidMcpGateway"
        private const val CHANNEL = "mcp_gateway"

        @Volatile
        internal var current = GatewayState(R.string.gateway_stopped)
            private set
    }
}
