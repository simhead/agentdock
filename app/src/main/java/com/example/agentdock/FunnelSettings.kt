package com.example.agentdock

import android.content.Context
import android.net.Uri
import android.util.AtomicFile
import android.util.Base64
import org.json.JSONArray
import java.security.MessageDigest
import java.security.SecureRandom
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.util.UUID

internal object FunnelSettings {
    private const val MAX_CONFIG_BYTES = 32 * 1024

    fun config(context: Context): File = File(context.filesDir, "funnel.json")

    fun pairedConfig(context: Context): File = File(context.filesDir, "paired-funnel.json")

    fun revokePairings(context: Context, pairingCode: File?) {
        if (pairingCode != null && pairingCode.exists() && !pairingCode.delete()) {
            throw IOException("Could not remove the active pairing code")
        }
        val marker = File(context.filesDir, "agentdock-oauth-grants.json.revoke")
        atomicWrite(marker, UUID.randomUUID().toString().toByteArray(Charsets.UTF_8))
    }

    fun preparePairedConfig(context: Context): File {
        val target = pairedConfig(context)
        if (target.isFile) return target
        val hostname = runCatching { JSONObject(config(context).readText()).getString("hostname") }
            .getOrDefault("agentdock")
        val muse = JSONObject().put("redirect_uris", JSONArray(listOf(
            "https://agent.meta.ai/api/hatch/oauth/callback",
            "https://muse.ai/api/hatch/oauth/callback",
            "https://platform.muse.ai/oauth/credential-test/callback",
        ))).put("packages", JSONArray(listOf("com.kakao.talk")))
        val json = JSONObject().put("hostname", hostname)
            .put("clients", JSONObject().put("agentdock-muse", muse))
        atomicWrite(target, json.toString().toByteArray(Charsets.UTF_8))
        return target
    }

    fun issuePairingCode(target: File): String {
        val flags = Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP
        val random = ByteArray(12).also { SecureRandom().nextBytes(it) }
        val code = Base64.encodeToString(random, flags)
        val digest = MessageDigest.getInstance("SHA-256").digest(code.toByteArray(Charsets.UTF_8))
        val state = JSONObject().put("digest", Base64.encodeToString(digest, flags))
            .put("expires", System.currentTimeMillis() / 1000 + 300)
        atomicWrite(target, state.toString().toByteArray(Charsets.UTF_8))
        return code
    }

    fun import(context: Context, source: Uri) {
        val bytes = context.contentResolver.openInputStream(source)?.use { input ->
            val buffer = ByteArray(MAX_CONFIG_BYTES + 1)
            var size = 0
            while (size < buffer.size) {
                val read = input.read(buffer, size, buffer.size - size)
                if (read == -1) break
                size += read
            }
            require(size in 1..MAX_CONFIG_BYTES)
            buffer.copyOf(size)
        } ?: throw IOException("No configuration document")
        val parsed = JSONObject(bytes.toString(Charsets.UTF_8))
        require(parsed.has("hostname"))
        val target = if (parsed.has("clients")) {
            require(parsed.getJSONObject("clients").length() > 0 && !parsed.has("issuer"))
            pairedConfig(context)
        } else {
            require(parsed.has("issuer") && parsed.has("grants"))
            config(context)
        }
        atomicWrite(target, bytes)
    }

    private fun atomicWrite(file: File, bytes: ByteArray) {
        val target = AtomicFile(file)
        val output = target.startWrite()
        try {
            output.write(bytes)
            target.finishWrite(output)
        } catch (e: IOException) {
            target.failWrite(output)
            throw e
        }
    }

    fun readStatus(file: File?): Status? {
        if (file == null || file.length() == 0L) return null
        return try {
            val value = JSONObject(file.readText())
            val login = Uri.parse(value.optString("login_url")).takeIf {
                it.scheme == "https" && it.host == "login.tailscale.com" && it.userInfo == null
            }
            Status(value.getString("status"), login, value.optString("endpoint"),
                value.optString("problem"), value.optString("device"), value.optString("address"))
        } catch (_: Exception) {
            null
        }
    }

    data class Status(
        val phase: String,
        val login: Uri?,
        val endpoint: String,
        val problem: String,
        val device: String,
        val address: String,
    )
}
