package dev.tetherx.app.ui.theme

import android.provider.Settings
import androidx.compose.animation.core.CubicBezierEasing
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.Spring
import androidx.compose.animation.core.SpringSpec
import androidx.compose.animation.core.spring
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalContext

/** Motion tokens (spec sec. 5.1): M3 easing/durations plus hand-tuned Expressive-style springs. */
object Motion {
    val EmphasizedDecelerate = CubicBezierEasing(0.05f, 0.7f, 0.1f, 1f)
    val EmphasizedAccelerate = CubicBezierEasing(0.3f, 0f, 0.8f, 0.15f)
    val Standard = FastOutSlowInEasing

    const val DurShort = 150
    const val DurMedium = 300
    const val DurLong = 450
    const val DurXLong = 600

    fun <T> springSpatialFast(): SpringSpec<T> = spring(dampingRatio = 0.6f, stiffness = 1400f)
    fun <T> springSpatialDefault(): SpringSpec<T> = spring(dampingRatio = 0.8f, stiffness = 380f)
    fun <T> springSpatialSlow(): SpringSpec<T> = spring(dampingRatio = 0.8f, stiffness = 200f)
    fun <T> springEffects(): SpringSpec<T> = spring(dampingRatio = Spring.DampingRatioNoBouncy, stiffness = 1600f)
}

/**
 * True when the user turned animations off (Developer options / Accessibility "Remove animations").
 * Infinite animations (pulsing rings, spinners) must render a static frame in that case.
 * Reading Settings.Global is an in-memory cached lookup; done once per composition entry.
 */
@Composable
fun rememberReducedMotion(): Boolean {
    val context = LocalContext.current
    return remember(context) {
        runCatching {
            Settings.Global.getFloat(context.contentResolver, Settings.Global.ANIMATOR_DURATION_SCALE, 1f) == 0f
        }.getOrDefault(false)
    }
}
