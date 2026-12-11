package dev.tetherx.app.ui.theme

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color

private val TetherXDarkColorScheme = darkColorScheme(
    primary = Color(0xFF38BDF8),
    onPrimary = Color(0xFF042030),
    primaryContainer = Color(0xFF0C3B54),
    onPrimaryContainer = Color(0xFFC5EBFF),
    secondary = Color(0xFF34D399),
    onSecondary = Color(0xFF03281B),
    secondaryContainer = Color(0xFF10382B),
    onSecondaryContainer = Color(0xFFB7F4DB),
    tertiary = Color(0xFFFBBF24),
    background = Color(0xFF0B0F14),
    onBackground = Color(0xFFE6EDF3),
    surface = Color(0xFF0F141B),
    onSurface = Color(0xFFE6EDF3),
    surfaceVariant = Color(0xFF1A222D),
    onSurfaceVariant = Color(0xFF9AA7B8),
    outline = Color(0xFF2D3846),
    error = Color(0xFFF87171),
    errorContainer = Color(0xFF4C1D1D),
    onErrorContainer = Color(0xFFFEE2E2),
)

/** App-wide Material theme. Owned by the design-system engineer. */
@Composable
fun TetherXTheme(content: @Composable () -> Unit) {
    MaterialTheme(colorScheme = TetherXDarkColorScheme, content = content)
}
