package dev.tetherx.app.ui

import dev.tetherx.app.net.SplitTunnelMode
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.service.ServiceState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class UiHelpersTest {

    @Test
    fun formatMbpsHandlesZeroNegativeNonFiniteAndScales() {
        assertEquals("0.00 Mbps", formatMbps(0.0))
        assertEquals("0.00 Mbps", formatMbps(-1.5))
        assertEquals("0.00 Mbps", formatMbps(Double.NaN))
        assertEquals("0.00 Mbps", formatMbps(Double.POSITIVE_INFINITY))
        assertEquals("0.42 Mbps", formatMbps(0.424))
        assertEquals("9.85 Mbps", formatMbps(9.851))
        assertEquals("48.3 Mbps", formatMbps(48.34))
        assertEquals("412 Mbps", formatMbps(412.4))
    }

    @Test
    fun formatRttMsHandlesDisconnectedAndRanges() {
        assertEquals("--", formatRttMs(1.5, connected = false))
        assertEquals("--", formatRttMs(0.0, connected = true))
        assertEquals("--", formatRttMs(-2.0, connected = true))
        assertEquals("--", formatRttMs(Double.NaN, connected = true))
        assertEquals("0.6 ms", formatRttMs(0.64, connected = true))
        assertEquals("4.2 ms", formatRttMs(4.23, connected = true))
        assertEquals("128 ms", formatRttMs(128.4, connected = true))
    }

    @Test
    fun formatBytesScalesUnitsCleanly() {
        assertEquals("0 B", formatBytes(0L))
        assertEquals("0 B", formatBytes(-10L))
        assertEquals("512 B", formatBytes(512L))
        assertEquals("1.5 KB", formatBytes(1536L))
        assertEquals("2.5 MB", formatBytes(2_621_440L))
        assertEquals("1.25 GB", formatBytes(1_342_177_280L))
    }

    @Test
    fun transportBadgeAndModeLabelsNormalizeInputs() {
        assertEquals("ADB", transportBadgeLabel("adb"))
        assertEquals("ADB", transportBadgeLabel(" ADB "))
        assertEquals("AOA", transportBadgeLabel("aoa"))
        assertEquals("NONE", transportBadgeLabel("none"))
        assertEquals("NONE", transportBadgeLabel(""))

        assertEquals("Both Ways", modeDisplayName("both"))
        assertEquals("PC → Phone", modeDisplayName("reverse"))
        assertEquals("Phone → PC", modeDisplayName("forward"))
        assertEquals("USB LAN", modeDisplayName("lan"))
        assertEquals("Phone → PC", modeDisplayName("unknown"))
        assertEquals("Phone → PC", modeDisplayName(""))
    }

    @Test
    fun filterAndSortAppsExcludesSelfFiltersByQueryAndSystemFlagAndSortsSelectedFirst() {
        val sample = listOf(
            InstalledAppItem("dev.tetherx.app", "TetherX", isSystemApp = false),
            InstalledAppItem("com.android.settings", "Settings", isSystemApp = true),
            InstalledAppItem("org.mozilla.firefox", "Firefox", isSystemApp = false),
            InstalledAppItem("com.android.chrome", "Chrome", isSystemApp = false),
            InstalledAppItem("com.google.android.youtube", "YouTube", isSystemApp = false),
        )

        val userAppsOnly = filterAndSortApps(
            apps = sample,
            query = "",
            showSystemApps = false,
            selectedPackages = setOf("org.mozilla.firefox"),
        )
        assertFalse(userAppsOnly.any { it.packageName == "dev.tetherx.app" })
        assertFalse(userAppsOnly.any { it.isSystemApp })
        assertEquals(
            listOf("org.mozilla.firefox", "com.android.chrome", "com.google.android.youtube"),
            userAppsOnly.map { it.packageName },
        )

        val queryByPackage = filterAndSortApps(
            apps = sample,
            query = "android.",
            showSystemApps = true,
            selectedPackages = emptySet(),
        )
        assertEquals(
            listOf("com.android.chrome", "com.google.android.youtube", "com.android.settings"),
            queryByPackage.map { it.packageName },
        )

        val queryByLabel = filterAndSortApps(
            apps = sample,
            query = "FIRE",
            showSystemApps = false,
            selectedPackages = emptySet(),
        )
        assertEquals(listOf("org.mozilla.firefox"), queryByLabel.map { it.packageName })
    }

    @Test
    fun togglePackageSelectionAndPolicySummaryBehaveCorrectly() {
        val added = togglePackageSelection(setOf("a.b"), "c.d")
        assertEquals(setOf("a.b", "c.d"), added)
        val removed = togglePackageSelection(added, "a.b")
        assertEquals(setOf("c.d"), removed)

        assertTrue(
            policySummaryText(SplitTunnelPolicy(SplitTunnelMode.ALL, emptySet()))
                .contains("All apps", ignoreCase = true),
        )
        assertTrue(
            policySummaryText(SplitTunnelPolicy(SplitTunnelMode.EXCLUDE_SELECTED, setOf("a", "b")))
                .contains("2"),
        )
        assertTrue(
            policySummaryText(SplitTunnelPolicy(SplitTunnelMode.INCLUDE_SELECTED, setOf("a")))
                .contains("1"),
        )
    }

    @Test
    fun shouldAutoStartForIntentHandlesWakeColdLaunchAoaAndRotation() {
        // Cold launch via WakeActivity (--ez auto_start true) starts service when stopped.
        assertTrue(
            MainActivity.shouldAutoStartForIntent(
                action = null,
                hasAutoStartExtra = true,
                allowAutoStart = true,
                isColdLaunch = true,
                serviceRunning = false,
            ),
        )
        // Cold launch via launcher ACTION_MAIN or bare `am start` starts service when stopped.
        assertTrue(
            MainActivity.shouldAutoStartForIntent(
                action = "android.intent.action.MAIN",
                hasAutoStartExtra = false,
                allowAutoStart = true,
                isColdLaunch = true,
                serviceRunning = false,
            ),
        )
        assertTrue(
            MainActivity.shouldAutoStartForIntent(
                action = null,
                hasAutoStartExtra = false,
                allowAutoStart = true,
                isColdLaunch = true,
                serviceRunning = false,
            ),
        )
        // Warm onNewIntent with EXTRA_AUTO_START (WakeActivity) starts service if previously stopped.
        assertTrue(
            MainActivity.shouldAutoStartForIntent(
                action = null,
                hasAutoStartExtra = true,
                allowAutoStart = true,
                isColdLaunch = false,
                serviceRunning = false,
            ),
        )
        // Warm onNewIntent from status notification (no action, no extra) does NOT restart stopped service.
        assertFalse(
            MainActivity.shouldAutoStartForIntent(
                action = null,
                hasAutoStartExtra = false,
                allowAutoStart = true,
                isColdLaunch = false,
                serviceRunning = false,
            ),
        )
        // Configuration change / rotation (allowAutoStart=false) does NOT restart after manual stop.
        assertFalse(
            MainActivity.shouldAutoStartForIntent(
                action = "android.intent.action.MAIN",
                hasAutoStartExtra = true,
                allowAutoStart = false,
                isColdLaunch = false,
                serviceRunning = false,
            ),
        )
        // AOA accessory attach uses attachAoaAccessoryToService, not startTetherXService.
        assertFalse(
            MainActivity.shouldAutoStartForIntent(
                action = "android.hardware.usb.action.USB_ACCESSORY_ATTACHED",
                hasAutoStartExtra = false,
                allowAutoStart = true,
                isColdLaunch = true,
                serviceRunning = false,
            ),
        )
        // Already running service does not re-trigger start.
        assertFalse(
            MainActivity.shouldAutoStartForIntent(
                action = null,
                hasAutoStartExtra = true,
                allowAutoStart = true,
                isColdLaunch = true,
                serviceRunning = true,
            ),
        )
    }

    @Test
    fun heroStatusCopyAndHotspotBypassReflectModesAndConnectionState() {
        val stopped = ServiceState(running = false, connected = false, mode = "forward", status = "idle")
        assertEquals("Paused", heroStatusCopy(stopped).headline)
        assertFalse(isHotspotBypassActive(stopped))

        val listening = ServiceState(running = true, connected = false, mode = "forward", status = "listening")
        assertEquals("Ready for Your Computer", heroStatusCopy(listening).headline)
        assertFalse(isHotspotBypassActive(listening))

        val activeForward = ServiceState(
            running = true,
            connected = true,
            mode = "forward",
            status = "active",
            physicalNetworkAvailable = true,
            physicalNetworkType = "cellular",
        )
        assertEquals("Sharing Phone Data → PC", heroStatusCopy(activeForward).headline)
        assertEquals("Your computer is using this phone's internet", heroStatusCopy(activeForward).subtext)
        assertTrue(isHotspotBypassActive(activeForward))

        val activeForwardNoUplink = activeForward.copy(physicalNetworkAvailable = false)
        assertFalse(isHotspotBypassActive(activeForwardNoUplink))

        val activeReverse = ServiceState(
            running = true,
            connected = true,
            mode = "reverse",
            status = "active",
            physicalNetworkAvailable = true,
        )
        assertEquals("Using PC Internet → Phone", heroStatusCopy(activeReverse).headline)
        assertFalse(isHotspotBypassActive(activeReverse))

        val activeBoth = ServiceState(
            running = true,
            connected = true,
            mode = "both",
            status = "active",
            physicalNetworkAvailable = true,
        )
        assertEquals("Sharing Both Ways", heroStatusCopy(activeBoth).headline)
        assertTrue(isHotspotBypassActive(activeBoth))

        val activeLan = ServiceState(
            running = true,
            connected = true,
            mode = "lan",
            status = "active",
            physicalNetworkAvailable = true,
        )
        assertEquals("Private USB LAN Active", heroStatusCopy(activeLan).headline)
        assertFalse(isHotspotBypassActive(activeLan))
    }

    @Test
    fun smartVpnPromptGatingSkipsForwardModeAndPromptsWhenVpnNeeded() {
        // Default forward mode does NOT prompt for VPN permission when ungranted.
        assertFalse(
            shouldPromptVpnPermission(
                selectedMode = "forward",
                vpnPrepared = false,
                vpnConsentRequiredBySession = false,
            ),
        )
        // If notifications & battery are already ready in forward mode, hide banner completely.
        assertFalse(
            shouldShowReadinessBanner(
                selectedMode = "forward",
                vpnPrepared = false,
                notificationsGranted = true,
                batteryExempt = true,
                vpnConsentRequiredBySession = false,
            ),
        )
        // If battery exemption is missing in forward mode, banner shows (for optional recommendation),
        // while VPN prompt remains suppressed.
        assertTrue(
            shouldShowReadinessBanner(
                selectedMode = "forward",
                vpnPrepared = false,
                notificationsGranted = true,
                batteryExempt = false,
                vpnConsentRequiredBySession = false,
            ),
        )

        // VPN-requiring modes prompt when VPN is not prepared.
        for (vpnMode in listOf("reverse", "both", "lan")) {
            assertTrue(
                shouldPromptVpnPermission(
                    selectedMode = vpnMode,
                    vpnPrepared = false,
                    vpnConsentRequiredBySession = false,
                ),
            )
            assertFalse(
                shouldPromptVpnPermission(
                    selectedMode = vpnMode,
                    vpnPrepared = true,
                    vpnConsentRequiredBySession = false,
                ),
            )
        }

        // Session-level vpnConsentRequired always prompts.
        assertTrue(
            shouldPromptVpnPermission(
                selectedMode = "forward",
                vpnPrepared = false,
                vpnConsentRequiredBySession = true,
            ),
        )
    }
}
