package com.example.agentdock

import android.app.Activity
import android.app.AlertDialog
import android.app.NotificationManager
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.graphics.Typeface
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.provider.Settings
import android.text.InputType
import android.view.Gravity
import android.view.View
import android.view.ViewGroup.LayoutParams.WRAP_CONTENT
import android.view.WindowInsets
import android.view.WindowInsetsController
import android.view.WindowManager
import android.widget.Button
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast

class MainActivity : Activity() {
    private val handler = Handler(Looper.getMainLooper())
    private val ui by lazy { DockUi(this) }

    private lateinit var gatewayBadge: TextView
    private lateinit var gatewayDescription: TextView
    private lateinit var endpointRow: LinearLayout
    private lateinit var endpointText: TextView
    private lateinit var startPublic: Button
    private lateinit var stopGateway: Button
    private lateinit var signIn: Button
    private lateinit var tailscaleSettings: Button
    private lateinit var tailnetDevice: TextView
    private lateinit var pairDescription: TextView
    private lateinit var generatePairing: Button
    private lateinit var pairingPanel: LinearLayout
    private lateinit var pairingText: TextView
    private lateinit var pairingTimer: TextView
    private lateinit var accessStatus: TextView
    private lateinit var allowedSummary: TextView

    private var advanced: AdvancedControls? = null
    private var pairingExpires = 0L
    private var startPendingUntil = 0L
    private var lastConnection: ConnectionState? = null

    private val refresh = object : Runnable {
        override fun run() {
            renderConnection()
            handler.postDelayed(this, 250)
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)

        val content = ui.column()
        val scroll = ScrollView(this).apply {
            setBackgroundColor(DockPalette.background)
            isFillViewport = true
            clipToPadding = false
            addView(content)
        }
        ui.run { content.padding(20, 14, 20, 24) }
        val screen = FrameLayout(this).apply { addView(scroll) }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val navigationSurface = View(this).apply {
                setBackgroundColor(DockPalette.hero)
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            screen.addView(navigationSurface, FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, 0, Gravity.BOTTOM,
            ))
            screen.setOnApplyWindowInsetsListener { _, insets ->
                val bars = insets.getInsets(
                    WindowInsets.Type.systemBars() or WindowInsets.Type.displayCutout()
                        or WindowInsets.Type.ime(),
                )
                content.setPadding(ui.dp(20) + bars.left, ui.dp(14) + bars.top,
                    ui.dp(20) + bars.right, ui.dp(24) + bars.bottom)
                val navigationHeight = insets.getInsets(WindowInsets.Type.navigationBars()).bottom
                if (navigationSurface.layoutParams.height != navigationHeight) {
                    val params = navigationSurface.layoutParams
                    params.height = navigationHeight
                    navigationSurface.layoutParams = params
                }
                insets
            }
        } else {
            scroll.fitsSystemWindows = true
        }

        ui.run {
            content.add(makeHeader())
            content.add(makeGatewayCard(), 20)
            content.add(makePairingCard(), 14)
            content.add(makeNotificationsCard(), 14)
        }
        setContentView(screen)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            window.isNavigationBarContrastEnforced = false
            window.insetsController?.setSystemBarsAppearance(
                WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS,
                WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS or
                    WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS,
            )
        }
    }

    private fun makeHeader() = ui.row().apply {
        addView(ImageView(this@MainActivity).apply {
            setImageResource(R.drawable.ic_agentdock)
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }, LinearLayout.LayoutParams(ui.dp(43), ui.dp(43)))
        val title = ui.text(25f, DockPalette.ink, strong = true).apply {
            setText(R.string.app_name)
            isAccessibilityHeading = true
        }
        ui.run { addWeighted(title, 12) }
        addView(ui.button(R.string.advanced_title, action = ::showAdvanced),
            LinearLayout.LayoutParams(WRAP_CONTENT, WRAP_CONTENT).apply { marginStart = ui.dp(6) })
    }

    private fun makeGatewayCard() = ui.column().apply {
        background = ui.heroBackground()
        ui.run { padding(20, 19, 20, 19) }
        val header = ui.row().apply {
            val title = ui.text(22f, DockPalette.heroText, strong = true).apply {
                setText(R.string.gateway_title)
                isAccessibilityHeading = true
            }
            ui.run { addWeighted(title) }
            gatewayBadge = ui.text(12f, DockPalette.heroText, strong = true).apply {
                gravity = Gravity.CENTER
                ui.run { padding(11, 6, 11, 6) }
            }
            addView(gatewayBadge, LinearLayout.LayoutParams(WRAP_CONTENT, WRAP_CONTENT).apply {
                marginStart = ui.dp(8)
            })
        }

        gatewayDescription = ui.text(15f, DockPalette.heroMuted)
        endpointText = ui.text(13f, DockPalette.heroText).apply {
            typeface = Typeface.MONOSPACE
            setTextIsSelectable(true)
        }
        endpointRow = ui.column().apply {
            background = ui.background(DockPalette.heroField, 14)
            ui.run {
                padding(13, 10, 13, 10)
                add(text(12f, DockPalette.heroMuted, strong = true).apply { setText(R.string.gateway_endpoint) })
                add(endpointText, 4)
                add(button(R.string.copy_endpoint, DockUi.ButtonStyle.OnDark) { copyEndpoint() }, 5)
            }
        }
        startPublic = ui.button(R.string.funnel_paired_start, DockUi.ButtonStyle.Mint) {
            startGateway(GatewayService.ACTION_START_PAIRED_FUNNEL)
        }
        signIn = ui.button(R.string.funnel_sign_in, DockUi.ButtonStyle.Mint) {
            FunnelSettings.readStatus(GatewayService.current.funnelStatus)?.login?.let {
                startActivity(Intent(Intent.ACTION_VIEW, it))
            }
        }
        tailnetDevice = ui.text(13f, DockPalette.heroMuted).apply { setTextIsSelectable(true) }
        tailscaleSettings = ui.button(R.string.open_tailscale_settings, DockUi.ButtonStyle.Mint) {
            val problem = connectionState().funnel?.problem
            val page = if (problem == "funnel_permission") "acls/file" else "dns"
            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse("https://login.tailscale.com/admin/$page")))
        }
        stopGateway = ui.button(R.string.stop_gateway, DockUi.ButtonStyle.OnDark) {
            startPendingUntil = 0L
            clearPairing()
            stopService(Intent(this@MainActivity, GatewayService::class.java))
            renderConnection()
        }
        ui.run {
            add(header)
            add(gatewayDescription, 8)
            add(tailnetDevice, 9)
            add(endpointRow, 12)
            add(startPublic, 14)
            add(signIn, 14)
            add(tailscaleSettings, 14)
            add(stopGateway, 8)
        }
    }

    private fun makePairingCard() = ui.card().apply {
        pairingPanel = ui.column().apply {
            background = ui.background(DockPalette.tint, 15)
            ui.run { padding(12, 11, 12, 11) }
        }
        pairingText = ui.text(21f, DockPalette.ink, strong = true).apply {
            typeface = Typeface.MONOSPACE
            setTextIsSelectable(true)
            gravity = Gravity.CENTER
        }
        pairingTimer = ui.text(12f, DockPalette.green, strong = true).apply { gravity = Gravity.CENTER }
        ui.run {
            pairingPanel.add(pairingText)
            pairingPanel.add(pairingTimer, 3)
        }
        pairDescription = ui.text(14f, DockPalette.muted)
        generatePairing = ui.button(R.string.funnel_generate_pairing, DockUi.ButtonStyle.Primary) {
            val file = GatewayService.current.pairingFile ?: return@button
            runCatching { FunnelSettings.issuePairingCode(file) }
                .onSuccess { code ->
                    pairingExpires = SystemClock.elapsedRealtime() + 300_000
                    pairingText.text = code
                    renderPairingCode()
                }
                .onFailure { toast(R.string.funnel_pairing_failed) }
        }
        ui.run {
            add(sectionTitle(R.string.pair_title))
            add(pairDescription, 6)
            add(generatePairing, 12)
            add(pairingPanel, 10)
            add(button(R.string.revoke_pairings) { confirmPairingRevocation() }, 8)
        }
    }

    private fun confirmPairingRevocation() {
        AlertDialog.Builder(this)
            .setTitle(R.string.revoke_pairings)
            .setMessage(R.string.revoke_pairings_confirm)
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.revoke_pairings_action) { _, _ ->
                runCatching { FunnelSettings.revokePairings(this, GatewayService.current.pairingFile) }
                    .onSuccess {
                        clearPairing()
                        toast(R.string.pairings_revoked)
                    }
                    .onFailure { toast(R.string.revoke_pairings_failed) }
            }
            .show()
    }

    private fun makeNotificationsCard() = ui.card().apply {
        val header = ui.row().apply {
            ui.run { addWeighted(sectionTitle(R.string.notification_sources)) }
            accessStatus = ui.text(12f, DockPalette.green, strong = true).apply {
                gravity = Gravity.CENTER
                ui.run { padding(9, 5, 9, 5) }
            }
            addView(accessStatus, LinearLayout.LayoutParams(WRAP_CONTENT, WRAP_CONTENT).apply {
                marginStart = ui.dp(7)
            })
        }
        allowedSummary = ui.text(14f, DockPalette.muted)
        ui.run {
            add(header)
            add(allowedSummary, 7)
            add(button(R.string.manage_notification_apps) { showNotificationApps() }, 12)
            add(button(R.string.open_notification_access) {
                startActivity(Intent(Settings.ACTION_NOTIFICATION_LISTENER_SETTINGS))
            }, 6)
            add(text(13f, DockPalette.muted).apply { setText(R.string.notification_history_help) }, 12)
            add(button(R.string.notification_history_title) { showNotificationHistory() }, 6)
        }
    }

    private fun showNotificationHistory() {
        val apps = NotificationSources.allowed(this).sorted()
        if (apps.isEmpty()) {
            toast(R.string.notification_history_requires_sources)
            return
        }
        val selected = runCatching { NotificationHistory.sources(this).toMutableSet() }.getOrElse {
            toast(R.string.notification_history_error)
            return
        }
        val labels = apps.map { if (it == KAKAO_PACKAGE) "KakaoTalk" else it }.toTypedArray()
        AlertDialog.Builder(this)
            .setTitle(R.string.notification_history_title)
            .setMultiChoiceItems(labels, BooleanArray(apps.size) { apps[it] in selected }) { _, index, checked ->
                if (checked) selected.add(apps[index]) else selected.remove(apps[index])
            }
            .setPositiveButton(R.string.notification_history_save) { _, _ ->
                runCatching { NotificationHistory.setSources(this, selected.intersect(NotificationSources.allowed(this))) }
                    .onSuccess { toast(R.string.notification_history_saved) }
                    .onFailure { toast(R.string.notification_history_error) }
            }
            .setNegativeButton(android.R.string.cancel, null)
            .setNeutralButton(R.string.notification_history_clear) { _, _ ->
                AlertDialog.Builder(this)
                    .setTitle(R.string.notification_history_clear)
                    .setMessage(R.string.notification_history_clear_confirm)
                    .setNegativeButton(android.R.string.cancel, null)
                    .setPositiveButton(R.string.notification_history_clear) { _, _ ->
                        runCatching { NotificationHistory.clear(this) }
                            .onSuccess { toast(R.string.notification_history_cleared) }
                            .onFailure { toast(R.string.notification_history_error) }
                    }
                    .show()
            }
            .show()
    }

    private fun sectionTitle(label: Int) = ui.text(19f, DockPalette.ink, strong = true).apply {
        setText(label)
        isAccessibilityHeading = true
    }

    private fun showNotificationApps() {
        val settings = ui.column()
        ui.run { settings.padding(23, 6, 23, 12) }
        val field = EditText(this).apply {
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE or
                InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            setHint(R.string.notification_source_example)
            setText(NotificationSources.allowed(this@MainActivity).sorted().joinToString("\n"))
            minLines = 2
            maxLines = 6
        }
        ui.run {
            settings.add(text(14f, DockPalette.muted).apply { setText(R.string.notification_sources_help) })
            settings.add(field, 8)
            settings.add(button(R.string.add_kakaotalk) {
                val current = packageEntries(field)
                if (KAKAO_PACKAGE !in current) field.setText((current + KAKAO_PACKAGE).joinToString("\n"))
                field.error = null
            }, 8)
        }
        val dialog = AlertDialog.Builder(this)
            .setTitle(R.string.manage_notification_apps)
            .setView(settings)
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.save_notification_sources, null)
            .create()
        dialog.window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        dialog.show()
        dialog.window?.setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_STATE_ALWAYS_HIDDEN)
        dialog.getButton(AlertDialog.BUTTON_NEGATIVE).isAllCaps = false
        dialog.getButton(AlertDialog.BUTTON_POSITIVE).isAllCaps = false
        dialog.getButton(AlertDialog.BUTTON_POSITIVE).setOnClickListener {
            val entries = packageEntries(field)
            if (entries.size > 20 || !entries.all(NotificationSources::isPackageId)) {
                field.error = getString(R.string.invalid_notification_sources)
            } else {
                runCatching { NotificationSources.save(this, entries) }
                    .onSuccess {
                        renderNotifications()
                        toast(R.string.notification_sources_saved)
                        dialog.dismiss()
                    }
                    .onFailure { toast(R.string.notification_history_error) }
            }
        }
    }

    private fun packageEntries(field: EditText): Set<String> =
        field.text.toString().split(',', '\n').map(String::trim).filter(String::isNotEmpty).toSet()

    private fun showAdvanced() {
        val settings = ui.column().apply { ui.run { padding(22, 5, 22, 18) } }
        val scroll = ScrollView(this).apply { addView(settings) }
        val dialog = AlertDialog.Builder(this)
            .setTitle(R.string.advanced_title)
            .setView(scroll)
            .setPositiveButton(android.R.string.ok, null)
            .create()
        val importConfig = ui.button(R.string.funnel_import) {
            dialog.dismiss()
            @Suppress("DEPRECATION")
            startActivityForResult(Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
                addCategory(Intent.CATEGORY_OPENABLE)
                type = "*/*"
            }, PICK_FUNNEL_CONFIG)
        }
        val startExternal = ui.button(R.string.funnel_start) {
            dialog.dismiss()
            startGateway(GatewayService.ACTION_START_FUNNEL)
        }
        val startLocal = ui.button(R.string.start_gateway) {
            dialog.dismiss()
            startGateway()
        }
        val token = ui.text(13f, DockPalette.ink).apply {
            typeface = Typeface.MONOSPACE
            setTextIsSelectable(true)
            visibility = View.GONE
        }
        val reveal = ui.button(R.string.show_token) {
            val shown = token.visibility == View.VISIBLE
            token.text = if (shown) "" else GatewayService.current.token.orEmpty()
            token.visibility = if (shown) View.GONE else View.VISIBLE
            (advanced?.reveal)?.setText(if (shown) R.string.show_token else R.string.hide_token)
        }
        val externalStatus = ui.text(13f, DockPalette.muted)
        ui.run {
            settings.add(sectionTitle(R.string.advanced_external))
            settings.add(externalStatus, 5)
            settings.add(importConfig, 8)
            settings.add(startExternal, 6)
            settings.add(sectionTitle(R.string.advanced_local), 19)
            settings.add(text(14f, DockPalette.muted).apply { setText(R.string.advanced_local_help) }, 5)
            settings.add(startLocal, 8)
            settings.add(reveal, 6)
            settings.add(token, 8)
        }
        advanced = AdvancedControls(importConfig, startExternal, startLocal, reveal, token, externalStatus)
        dialog.setOnDismissListener {
            token.text = ""
            advanced = null
        }
        dialog.window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        dialog.show()
        renderAdvanced(connectionState())
    }

    @Deprecated("Platform activity result callback")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        @Suppress("DEPRECATION")
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode != PICK_FUNNEL_CONFIG || resultCode != RESULT_OK) return
        val source = data?.data ?: return
        if (connectionState().running) return
        val result = runCatching { FunnelSettings.import(this, source) }
        toast(if (result.isSuccess) R.string.funnel_saved else R.string.funnel_invalid)
        renderConnection()
    }

    private fun startGateway(action: String? = null) {
        if (connectionState().running) return
        startPendingUntil = SystemClock.elapsedRealtime() + 1500
        startForegroundService(Intent(this, GatewayService::class.java).apply { this.action = action })
        renderConnection()
    }

    private fun copyEndpoint() {
        val address = endpointText.text
        if (address.isNullOrBlank()) return
        getSystemService(ClipboardManager::class.java)
            .setPrimaryClip(ClipData.newPlainText(getString(R.string.gateway_endpoint), address))
        if (Build.VERSION.SDK_INT < 33) toast(R.string.endpoint_copied)
    }

    private fun renderNotifications() {
        val granted = getSystemService(NotificationManager::class.java).isNotificationListenerAccessGranted(
            DockNotificationListener.component(this),
        )
        accessStatus.setText(if (granted) R.string.access_enabled else R.string.access_needed)
        accessStatus.setTextColor(if (granted) DockPalette.green else 0xFF74521C.toInt())
        accessStatus.background = ui.background(if (granted) DockPalette.tint else 0xFFFFF0D5.toInt(), 20)
        val allowed = NotificationSources.allowed(this)
        allowedSummary.text = when {
            allowed.isEmpty() -> getString(R.string.no_notification_apps)
            allowed == setOf(KAKAO_PACKAGE) -> getString(R.string.kakaotalk_allowed)
            allowed.size == 1 -> getString(R.string.single_app_allowed, allowed.first())
            else -> resources.getQuantityString(R.plurals.notification_apps_count, allowed.size, allowed.size)
        }
    }

    override fun onStart() {
        super.onStart()
        handler.post(refresh)
    }

    override fun onResume() {
        super.onResume()
        renderNotifications()
    }

    override fun onStop() {
        handler.removeCallbacks(refresh)
        advanced?.let {
            it.token.text = ""
            it.token.visibility = View.GONE
            it.reveal.setText(R.string.show_token)
        }
        super.onStop()
    }

    private fun connectionState(): ConnectionState {
        val service = GatewayService.current
        val funnel = FunnelSettings.readStatus(service.funnelStatus) ?: service.funnelFailure
        val starting = service.message == R.string.gateway_starting ||
            (service.token == null && SystemClock.elapsedRealtime() < startPendingUntil) ||
            (service.funnelStatus != null && funnel?.phase.let { it == null || it == "starting" })
        return ConnectionState(service, funnel, starting)
    }

    private fun renderConnection() {
        val state = connectionState()
        renderPairingCode()
        if (state == lastConnection) return
        lastConnection = state
        val phase = state.funnel?.phase
        val public = phase == "listening"
        val failed = phase == "failed" || state.service.message == R.string.gateway_failed
        val local = state.service.token != null && state.service.funnelStatus == null
        val waiting = phase == "login"
        val canPair = public && state.service.pairingFile != null
        val badge = when {
            failed -> R.string.gateway_needs_attention
            waiting -> R.string.gateway_sign_in_needed
            state.starting -> R.string.gateway_connecting
            public -> R.string.gateway_public
            local -> R.string.gateway_local
            else -> R.string.gateway_offline
        }
        gatewayBadge.setText(badge)
        gatewayBadge.setTextColor(if (failed || waiting) DockPalette.amber else DockPalette.mint)
        gatewayBadge.background = ui.background(DockPalette.heroField, 20)
        val problem = state.funnel?.problem
        gatewayDescription.setText(when {
            problem == "funnel_permission" -> R.string.funnel_permission_needed
            problem == "funnel_https" -> R.string.funnel_https_needed
            problem == "funnel_dns" -> R.string.funnel_dns_needed
            problem == "funnel_identity" -> R.string.funnel_identity_needed
            failed -> if (phase == "failed") R.string.funnel_failed else R.string.gateway_failed
            waiting -> R.string.funnel_waiting_login
            state.starting -> R.string.gateway_starting
            canPair -> R.string.gateway_ready_for_pairing
            public -> R.string.gateway_external_ready
            local -> R.string.gateway_local_help
            else -> R.string.gateway_idle_help
        })
        val canManageTailscale = problem in setOf("funnel_permission", "funnel_https", "funnel_dns")
        tailscaleSettings.visibility = if (canManageTailscale) View.VISIBLE else View.GONE
        val device = state.funnel?.device.orEmpty()
        val address = state.funnel?.address.orEmpty()
        tailnetDevice.text = if (canManageTailscale) listOf(device, address).filter(String::isNotEmpty).joinToString("\n") else ""
        tailnetDevice.visibility = if (tailnetDevice.text.isNotEmpty()) View.VISIBLE else View.GONE
        endpointText.text = if (public) state.funnel?.endpoint else if (local) getString(R.string.local_endpoint) else ""
        endpointRow.visibility = if (endpointText.text.isNullOrEmpty()) View.GONE else View.VISIBLE
        startPublic.visibility = if (state.running) View.GONE else View.VISIBLE
        stopGateway.visibility = if (state.running) View.VISIBLE else View.GONE
        signIn.visibility = if (waiting && state.funnel?.login != null) View.VISIBLE else View.GONE
        generatePairing.visibility = if (canPair) View.VISIBLE else View.GONE
        pairDescription.setText(when {
            canPair -> R.string.pair_instructions
            public || local -> R.string.pair_mode_required
            else -> R.string.pair_after_start
        })
        if (!canPair) clearPairing()
        renderAdvanced(state)
    }

    private fun renderAdvanced(state: ConnectionState) {
        val view = advanced ?: return
        val configured = FunnelSettings.config(this).isFile
        view.importConfig.isEnabled = !state.running
        view.startExternal.isEnabled = !state.running && configured
        view.startLocal.isEnabled = !state.running
        view.externalStatus.setText(if (configured) R.string.external_configuration_ready else R.string.external_configuration_needed)
        view.reveal.visibility = if (state.service.token != null) View.VISIBLE else View.GONE
        if (state.service.token == null) {
            view.token.text = ""
            view.token.visibility = View.GONE
            view.reveal.setText(R.string.show_token)
        }
    }

    private fun renderPairingCode() {
        val remaining = pairingExpires - SystemClock.elapsedRealtime()
        if (remaining <= 0L) {
            if (pairingPanel.visibility != View.GONE) clearPairing()
            return
        }
        val seconds = ((remaining + 999) / 1000).toInt()
        val time = getString(R.string.pairing_time, seconds / 60, seconds % 60)
        if (pairingTimer.text.toString() != time) pairingTimer.text = time
        pairingPanel.visibility = View.VISIBLE
    }

    private fun clearPairing() {
        pairingExpires = 0L
        pairingText.text = ""
        pairingTimer.text = ""
        pairingPanel.visibility = View.GONE
    }

    private fun toast(message: Int) = Toast.makeText(this, message, Toast.LENGTH_SHORT).show()

    private data class ConnectionState(
        val service: GatewayService.GatewayState,
        val funnel: FunnelSettings.Status?,
        val starting: Boolean,
    ) {
        val running get() = starting || service.token != null
    }

    private data class AdvancedControls(
        val importConfig: Button,
        val startExternal: Button,
        val startLocal: Button,
        val reveal: Button,
        val token: TextView,
        val externalStatus: TextView,
    )

    private companion object {
        const val PICK_FUNNEL_CONFIG = 20
        const val KAKAO_PACKAGE = "com.kakao.talk"
    }
}
