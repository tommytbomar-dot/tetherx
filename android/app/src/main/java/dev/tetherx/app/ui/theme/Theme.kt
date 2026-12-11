package dev.tetherx.app.ui.theme

import android.content.Context
import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/** One status role: hero container, text on it, the connect button fill, the icon on it, halo. */
@Immutable
data class StatusRole(
    val container: Color,
    val onContainer: Color,
    val button: Color,
    val onButton: Color,
    val halo: Color,
)

/**
 * Status colors. Deliberately NOT derived from dynamic color: a wallpaper must never make
 * "error" look like "connected".
 */
@Immutable
data class StatusColors(
    val idle: StatusRole,
    val connecting: StatusRole,
    val connected: StatusRole,
    val error: StatusRole,
    /** Download series (charts) and upload series. */
    val download: Color,
    val upload: Color,
    val good: Color,
    val warn: Color,
)

private val StatusLight = StatusColors(
    idle = StatusRole(
        container = Color(0xFFE3E9EB), onContainer = Color(0xFF3F484B),
        button = Color(0xFFDEE3E5), onButton = Color(0xFF3F484B), halo = Color.Transparent,
    ),
    connecting = StatusRole(
        container = Color(0xFFFFDEA6), onContainer = Color(0xFF271900),
        button = Color(0xFFF7BD48), onButton = Color(0xFF271900), halo = Color(0x40F7BD48),
    ),
    connected = StatusRole(
        container = Color(0xFFB4F1C7), onContainer = Color(0xFF00210E),
        button = Color(0xFF1E8E4E), onButton = Color(0xFFFFFFFF), halo = Color(0x4D1E8E4E),
    ),
    error = StatusRole(
        container = Color(0xFFFFDAD6), onContainer = Color(0xFF410002),
        button = Color(0xFFBA1A1A), onButton = Color(0xFFFFFFFF), halo = Color.Transparent,
    ),
    download = Color(0xFF006879),
    upload = Color(0xFF7C5800),
    good = Color(0xFF1E8E4E),
    warn = Color(0xFF7C5800),
)

private val StatusDark = StatusColors(
    idle = StatusRole(
        container = Color(0xFF252B2D), onContainer = Color(0xFFBFC8CB),
        button = Color(0xFF303638), onButton = Color(0xFFDEE3E5), halo = Color.Transparent,
    ),
    connecting = StatusRole(
        container = Color(0xFF3D2E00), onContainer = Color(0xFFFFDEA6),
        button = Color(0xFFF7BD48), onButton = Color(0xFF271900), halo = Color(0x40F7BD48),
    ),
    connected = StatusRole(
        container = Color(0xFF0F3820), onContainer = Color(0xFFB4F1C7),
        button = Color(0xFF4ADE80), onButton = Color(0xFF00210E), halo = Color(0x4D4ADE80),
    ),
    error = StatusRole(
        container = Color(0xFF410002), onContainer = Color(0xFFFFDAD6),
        button = Color(0xFFFFB4AB), onButton = Color(0xFF690005), halo = Color.Transparent,
    ),
    download = Color(0xFF5AD5F0),
    upload = Color(0xFFF7BD48),
    good = Color(0xFF4ADE80),
    warn = Color(0xFFF7BD48),
)

val LocalStatusColors = staticCompositionLocalOf { StatusDark }

/** Read-only accessor so call sites read like `TetherXTheme.status.connected`. */
object TetherXTheme {
    val status: StatusColors
        @Composable get() = LocalStatusColors.current
}

/**
 * UI-only preferences in SharedPreferences "tetherx_ui". Loaded off the main thread on first
 * composition; the toggle writes with apply() (async). Observed as Compose state.
 */
object UiPrefs {
    const val PREFS_NAME = "tetherx_ui"
    const val KEY_DYNAMIC_COLOR = "dynamic_color"

    /** Default OFF: the brand teal is the identity; dynamic color is opt-in. */
    val dynamicColor = mutableStateOf(false)
    @Volatile private var loaded = false

    val dynamicColorSupported: Boolean get() = Build.VERSION.SDK_INT >= Build.VERSION_CODES.S

    internal suspend fun load(context: Context) {
        if (loaded) return
        val value = withContext(Dispatchers.IO) {
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .getBoolean(KEY_DYNAMIC_COLOR, false)
        }
        loaded = true
        dynamicColor.value = value
    }

    fun setDynamicColor(context: Context, enabled: Boolean) {
        dynamicColor.value = enabled
        context.applicationContext
            .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putBoolean(KEY_DYNAMIC_COLOR, enabled)
            .apply()
    }
}

/**
 * App-wide theme. Follows system dark mode; brand teal schemes by default, wallpaper-based
 * dynamic color on Android 12+ when the user turns it on in Settings. Status colors stay fixed.
 */
@Composable
fun TetherXTheme(
    darkTheme: Boolean = isSystemInDarkTheme(),
    dynamicColor: Boolean = UiPrefs.dynamicColor.value,
    content: @Composable () -> Unit,
) {
    val context = LocalContext.current
    LaunchedEffect(Unit) { UiPrefs.load(context) }

    val useDynamic = dynamicColor && UiPrefs.dynamicColorSupported
    val scheme = remember(useDynamic, darkTheme, context) {
        when {
            useDynamic && Build.VERSION.SDK_INT >= Build.VERSION_CODES.S ->
                if (darkTheme) dynamicDarkColorScheme(context) else dynamicLightColorScheme(context)
            darkTheme -> TetherXDarkColors
            else -> TetherXLightColors
        }
    }
    CompositionLocalProvider(LocalStatusColors provides if (darkTheme) StatusDark else StatusLight) {
        MaterialTheme(
            colorScheme = scheme,
            typography = TetherXTypography,
            shapes = TetherXShapes,
            content = content,
        )
    }
}
