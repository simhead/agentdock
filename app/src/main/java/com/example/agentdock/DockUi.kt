package com.example.agentdock

import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.graphics.drawable.StateListDrawable
import android.view.Gravity
import android.view.View
import android.view.ViewGroup.LayoutParams.MATCH_PARENT
import android.view.ViewGroup.LayoutParams.WRAP_CONTENT
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView
import kotlin.math.roundToInt

internal object DockPalette {
    val background = Color.rgb(243, 245, 240)
    val surface = Color.WHITE
    val ink = Color.rgb(20, 43, 36)
    val muted = Color.rgb(76, 99, 89)
    val line = Color.rgb(215, 225, 218)
    val tint = Color.rgb(233, 244, 236)
    val green = Color.rgb(32, 99, 72)
    val hero = Color.rgb(20, 44, 38)
    val heroDeep = Color.rgb(18, 53, 43)
    val heroField = Color.rgb(39, 70, 60)
    val heroText = Color.rgb(247, 253, 248)
    val heroMuted = Color.rgb(192, 218, 203)
    val mint = Color.rgb(164, 240, 196)
    val amber = Color.rgb(255, 218, 153)
    val mutedButton = Color.rgb(222, 231, 223)
}

internal class DockUi(private val context: Context) {
    enum class ButtonStyle { Primary, Mint, Neutral, OnDark }

    fun dp(value: Int): Int = (value * context.resources.displayMetrics.density).roundToInt()

    fun background(color: Int, radius: Int, stroke: Int? = null) = GradientDrawable().apply {
        setColor(color)
        cornerRadius = dp(radius).toFloat()
        stroke?.let { setStroke(dp(1), it) }
    }

    fun heroBackground() = GradientDrawable(
        GradientDrawable.Orientation.TL_BR,
        intArrayOf(DockPalette.hero, DockPalette.heroDeep),
    ).apply { cornerRadius = dp(26).toFloat() }

    fun column() = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }

    fun row() = LinearLayout(context).apply {
        orientation = LinearLayout.HORIZONTAL
        gravity = Gravity.CENTER_VERTICAL
    }

    fun text(size: Float, color: Int, strong: Boolean = false) = TextView(context).apply {
        textSize = size
        setTextColor(color)
        typeface = Typeface.create(if (strong) "sans-serif-medium" else "sans-serif", Typeface.NORMAL)
        setLineSpacing(dp(2).toFloat(), 1f)
    }

    fun card() = column().apply {
        background = this@DockUi.background(DockPalette.surface, 24, DockPalette.line)
        padding(20, 18, 20, 18)
    }

    fun View.padding(left: Int, top: Int, right: Int, bottom: Int) =
        setPadding(dp(left), dp(top), dp(right), dp(bottom))

    fun LinearLayout.add(view: View, top: Int = 0) {
        addView(view, LinearLayout.LayoutParams(MATCH_PARENT, WRAP_CONTENT).apply {
            topMargin = dp(top)
        })
    }

    fun LinearLayout.addWeighted(view: View, start: Int = 0) {
        addView(view, LinearLayout.LayoutParams(0, WRAP_CONTENT, 1f).apply {
            marginStart = dp(start)
        })
    }

    fun button(label: Int, style: ButtonStyle = ButtonStyle.Neutral, action: () -> Unit): Button {
        val (fill, ink, border) = when (style) {
            ButtonStyle.Primary -> Triple(DockPalette.green, Color.WHITE, null)
            ButtonStyle.Mint -> Triple(DockPalette.mint, DockPalette.hero, null)
            ButtonStyle.Neutral -> Triple(DockPalette.tint, DockPalette.ink, DockPalette.line)
            ButtonStyle.OnDark -> Triple(DockPalette.heroField, DockPalette.heroText, null)
        }
        val fills = StateListDrawable().apply {
            addState(intArrayOf(-android.R.attr.state_enabled), background(DockPalette.mutedButton, 14))
            addState(intArrayOf(), background(fill, 14, border))
        }
        return Button(context).apply {
            setText(label)
            isAllCaps = false
            textSize = 14f
            typeface = Typeface.create("sans-serif-medium", Typeface.NORMAL)
            gravity = Gravity.CENTER
            minHeight = dp(48)
            minimumHeight = dp(48)
            minWidth = 0
            minimumWidth = 0
            setPadding(dp(12), dp(9), dp(12), dp(9))
            setTextColor(ColorStateList(
                arrayOf(intArrayOf(-android.R.attr.state_enabled), intArrayOf()),
                intArrayOf(DockPalette.muted, ink),
            ))
            stateListAnimator = null
            backgroundTintList = null
            background = RippleDrawable(
                ColorStateList.valueOf(if (style == ButtonStyle.Primary) 0x28FFFFFF else 0x20206348),
                fills,
                background(Color.WHITE, 14),
            )
            setOnClickListener { action() }
        }
    }
}
