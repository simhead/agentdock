package com.example.agentdock

import android.app.KeyguardManager
import android.app.NotificationManager
import android.content.Context
import android.os.Build
import android.os.PowerManager
import org.json.JSONObject

internal fun readPhoneStatus(context: Context): JSONObject {
    val notifications = context.getSystemService(NotificationManager::class.java)
    val power = context.getSystemService(PowerManager::class.java)
    val keyguard = context.getSystemService(KeyguardManager::class.java)
    return JSONObject()
        .put("platform", "android")
        .put("model", Build.MODEL)
        .put("android_release", Build.VERSION.RELEASE)
        .put("sdk_int", Build.VERSION.SDK_INT)
        .put("gateway_running", true)
        .put("app_notifications_enabled", notifications.areNotificationsEnabled())
        .put("interactive", power.isInteractive)
        .put("device_locked", keyguard.isDeviceLocked)
}
