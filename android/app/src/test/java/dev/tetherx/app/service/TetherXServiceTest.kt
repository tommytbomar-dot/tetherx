package dev.tetherx.app.service

import android.content.SharedPreferences
import dev.tetherx.app.net.SplitTunnelMode
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.net.SplitTunnelStore
import dev.tetherx.app.proto.TxProto
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class TetherXServiceTest {

    private class FakeVpnBuilder : TetherXService.VpnBuilderAdapter {
        var sessionName: String? = null
        var configuredMtu: Int = 0
        var configuredBlocking: Boolean = false
        val addresses = mutableListOf<Pair<String, Int>>()
        val routes = mutableListOf<Pair<String, Int>>()
        val dnsServers = mutableListOf<String>()
        val allowedApplications = mutableListOf<String>()
        val disallowedApplications = mutableListOf<String>()

        override fun setSession(session: String) {
            sessionName = session
        }

        override fun setMtu(mtu: Int) {
            configuredMtu = mtu
        }

        override fun addAddress(address: String, prefixLength: Int) {
            addresses.add(address to prefixLength)
        }

        override fun addRoute(address: String, prefixLength: Int) {
            routes.add(address to prefixLength)
        }

        override fun addDnsServer(address: String) {
            dnsServers.add(address)
        }

        override fun addAllowedApplication(packageName: String) {
            allowedApplications.add(packageName)
        }

        override fun addDisallowedApplication(packageName: String) {
            disallowedApplications.add(packageName)
        }

        override fun setBlocking(blocking: Boolean) {
            configuredBlocking = blocking
        }
    }

    private class InMemorySharedPreferences : SharedPreferences {
        private val data = LinkedHashMap<String, Any?>()
        private val listeners = mutableSetOf<SharedPreferences.OnSharedPreferenceChangeListener>()

        override fun getAll(): MutableMap<String, *> = LinkedHashMap(data)

        override fun getString(key: String?, defValue: String?): String? =
            (data[key] as? String) ?: defValue

        @Suppress("UNCHECKED_CAST")
        override fun getStringSet(key: String?, defValues: MutableSet<String>?): MutableSet<String>? =
            (data[key] as? Set<String>)?.toMutableSet() ?: defValues

        override fun getInt(key: String?, defValue: Int): Int = (data[key] as? Int) ?: defValue

        override fun getLong(key: String?, defValue: Long): Long = (data[key] as? Long) ?: defValue

        override fun getFloat(key: String?, defValue: Float): Float = (data[key] as? Float) ?: defValue

        override fun getBoolean(key: String?, defValue: Boolean): Boolean =
            (data[key] as? Boolean) ?: defValue

        override fun contains(key: String?): Boolean = data.containsKey(key)

        override fun edit(): SharedPreferences.Editor = object : SharedPreferences.Editor {
            private val pending = LinkedHashMap<String, Any?>()
            private var clearAll = false

            override fun putString(key: String?, value: String?): SharedPreferences.Editor = apply {
                if (key != null) pending[key] = value
            }

            override fun putStringSet(key: String?, values: MutableSet<String>?): SharedPreferences.Editor = apply {
                if (key != null) pending[key] = values?.toSet()
            }

            override fun putInt(key: String?, value: Int): SharedPreferences.Editor = apply {
                if (key != null) pending[key] = value
            }

            override fun putLong(key: String?, value: Long): SharedPreferences.Editor = apply {
                if (key != null) pending[key] = value
            }

            override fun putFloat(key: String?, value: Float): SharedPreferences.Editor = apply {
                if (key != null) pending[key] = value
            }

            override fun putBoolean(key: String?, value: Boolean): SharedPreferences.Editor = apply {
                if (key != null) pending[key] = value
            }

            override fun remove(key: String?): SharedPreferences.Editor = apply {
                if (key != null) pending[key] = null
            }

            override fun clear(): SharedPreferences.Editor = apply { clearAll = true }

            override fun commit(): Boolean {
                apply()
                return true
            }

            override fun apply() {
                if (clearAll) {
                    data.clear()
                }
                val changed = mutableListOf<String>()
                for ((k, v) in pending) {
                    if (v == null) {
                        data.remove(k)
                    } else {
                        data[k] = v
                    }
                    changed.add(k)
                }
                for (l in listeners.toList()) {
                    for (k in changed) {
                        l.onSharedPreferenceChanged(this@InMemorySharedPreferences, k)
                    }
                }
            }
        }

        override fun registerOnSharedPreferenceChangeListener(
            listener: SharedPreferences.OnSharedPreferenceChangeListener?,
        ) {
            if (listener != null) listeners.add(listener)
        }

        override fun unregisterOnSharedPreferenceChangeListener(
            listener: SharedPreferences.OnSharedPreferenceChangeListener?,
        ) {
            if (listener != null) listeners.remove(listener)
        }
    }

    @Test
    fun excludesSelfPackageFromVpn() {
        val helloConfig = TxProto.HelloPayload(
            version = 1,
            deviceId = "TETHERX-TEST01",
            mode = "both",
            ipv4 = "10.214.0.10",
            ipv6 = "fd7e:7e40::10",
            mtu = 1500,
            dns = listOf("10.214.0.1", "fd7e:7e40::1"),
        )

        // 1. ALL mode
        val allBuilder = FakeVpnBuilder()
        TetherXService.configureVpnBuilder(
            allBuilder,
            helloConfig,
            SplitTunnelPolicy(SplitTunnelMode.ALL, emptySet()),
        )
        assertTrue(allBuilder.disallowedApplications.contains(TetherXService.SELF_PACKAGE))
        assertTrue(allBuilder.allowedApplications.isEmpty())
        assertEquals(1500, allBuilder.configuredMtu)
        assertTrue(allBuilder.configuredBlocking)
        assertTrue(allBuilder.addresses.contains("10.214.0.10" to 24))
        assertTrue(allBuilder.addresses.contains("fd7e:7e40::10" to 64))
        assertTrue(allBuilder.routes.contains("0.0.0.0" to 0))
        assertTrue(allBuilder.routes.contains("::" to 0))
        assertEquals(listOf("10.214.0.1", "fd7e:7e40::1"), allBuilder.dnsServers)

        // 2. EXCLUDE_SELECTED mode
        val excludeBuilder = FakeVpnBuilder()
        TetherXService.configureVpnBuilder(
            excludeBuilder,
            helloConfig,
            SplitTunnelPolicy(
                mode = SplitTunnelMode.EXCLUDE_SELECTED,
                packages = setOf("com.android.chrome", "org.mozilla.firefox"),
            ),
        )
        assertTrue(excludeBuilder.disallowedApplications.contains(TetherXService.SELF_PACKAGE))
        assertTrue(excludeBuilder.disallowedApplications.contains("com.android.chrome"))
        assertTrue(excludeBuilder.disallowedApplications.contains("org.mozilla.firefox"))
        assertTrue(excludeBuilder.allowedApplications.isEmpty())

        // 3. INCLUDE_SELECTED mode (even if self-package is mistakenly listed in policy.packages)
        val includeBuilder = FakeVpnBuilder()
        TetherXService.configureVpnBuilder(
            includeBuilder,
            helloConfig,
            SplitTunnelPolicy(
                mode = SplitTunnelMode.INCLUDE_SELECTED,
                packages = setOf("com.termux", TetherXService.SELF_PACKAGE),
            ),
        )
        assertTrue(includeBuilder.disallowedApplications.contains(TetherXService.SELF_PACKAGE))
        assertTrue(includeBuilder.allowedApplications.contains("com.termux"))
        assertFalse(includeBuilder.allowedApplications.contains(TetherXService.SELF_PACKAGE))

        // 4. LAN-only mode routes only virtual LAN prefixes, not 0.0.0.0/0 or ::/0
        val lanBuilder = FakeVpnBuilder()
        TetherXService.configureVpnBuilder(
            lanBuilder,
            helloConfig.copy(mode = "lan"),
            SplitTunnelPolicy(SplitTunnelMode.ALL),
        )
        assertTrue(lanBuilder.disallowedApplications.contains(TetherXService.SELF_PACKAGE))
        assertFalse(lanBuilder.routes.contains("0.0.0.0" to 0))
        assertFalse(lanBuilder.routes.contains("::" to 0))
        assertTrue(lanBuilder.routes.contains("10.214.0.0" to 24))
        assertTrue(lanBuilder.routes.contains("fd7e:7e40::" to 64))
    }

    @Test
    fun persistsSplitTunnelPolicyAndResolvesPendingVpnConsentStatus() {
        val store = SplitTunnelStore(InMemorySharedPreferences())
        assertEquals(SplitTunnelPolicy(SplitTunnelMode.ALL, emptySet()), store.loadPolicy())

        val saved = SplitTunnelPolicy(
            mode = SplitTunnelMode.INCLUDE_SELECTED,
            packages = setOf("com.termux", "org.mozilla.firefox"),
        )
        store.savePolicy(saved)
        assertEquals(saved, store.loadPolicy())

        assertEquals("pending_vpn_consent", TetherXService.resolveHandshakeStatus("both", vpnPrepared = false))
        assertEquals("pending_vpn_consent", TetherXService.resolveHandshakeStatus("reverse", vpnPrepared = false))
        assertEquals("pending_vpn_consent", TetherXService.resolveHandshakeStatus("lan", vpnPrepared = false))
        assertEquals("ok", TetherXService.resolveHandshakeStatus("forward", vpnPrepared = false))
        assertEquals("ok", TetherXService.resolveHandshakeStatus("both", vpnPrepared = true))
    }

    @Test
    fun normalizesValidModesAndRejectsInvalidOnes() {
        assertEquals("both", TetherXService.normalizeMode("both"))
        assertEquals("forward", TetherXService.normalizeMode(" Forward "))
        assertEquals("reverse", TetherXService.normalizeMode("REVERSE"))
        assertEquals("lan", TetherXService.normalizeMode("lan"))
        assertEquals(null, TetherXService.normalizeMode(null))
        assertEquals(null, TetherXService.normalizeMode(""))
        assertEquals(null, TetherXService.normalizeMode("invalid"))
    }

    @Test
    fun serviceStateDefaultsToForwardModeWithoutVpnRequirement() {
        val state = ServiceState()
        assertEquals("forward", state.mode)
        assertFalse(TetherXService.requiresVpn(state.mode))
        assertTrue(TetherXService.allowsForward(state.mode))
        assertTrue(TetherXService.requiresVpn("both"))
        assertTrue(TetherXService.requiresVpn("reverse"))
        assertTrue(TetherXService.requiresVpn("lan"))
    }

    @Test
    fun physicalNetworkSelectionRejectsDunAndVpnAndFailsOverSeamlessly() {
        val dunCellular = TetherXService.PhysicalNetworkCandidate(
            key = "cell-dun",
            hasInternet = true,
            notVpn = true,
            isDun = true,
            isValidated = true,
            transportType = "cellular",
        )
        val vpnTunnel = TetherXService.PhysicalNetworkCandidate(
            key = "vpn",
            hasInternet = true,
            notVpn = false,
            isDun = false,
            isValidated = true,
            transportType = "other",
        )
        val noInternet = TetherXService.PhysicalNetworkCandidate(
            key = "local-wifi",
            hasInternet = false,
            notVpn = true,
            isDun = false,
            isValidated = false,
            transportType = "wifi",
        )
        val unvalidatedWifi = TetherXService.PhysicalNetworkCandidate(
            key = "wifi-unvalidated",
            hasInternet = true,
            notVpn = true,
            isDun = false,
            isValidated = false,
            transportType = "wifi",
        )
        val validatedWifi = TetherXService.PhysicalNetworkCandidate(
            key = "wifi-valid",
            hasInternet = true,
            notVpn = true,
            isDun = false,
            isValidated = true,
            transportType = "wifi",
        )
        val validatedCellular = TetherXService.PhysicalNetworkCandidate(
            key = "cell-5g",
            hasInternet = true,
            notVpn = true,
            isDun = false,
            isValidated = true,
            transportType = "cellular",
        )

        assertFalse(TetherXService.isEligiblePhysicalNetwork(dunCellular))
        assertFalse(TetherXService.isEligiblePhysicalNetwork(vpnTunnel))
        assertFalse(TetherXService.isEligiblePhysicalNetwork(noInternet))
        assertFalse(TetherXService.isEligiblePhysicalNetwork(null))
        assertTrue(TetherXService.isEligiblePhysicalNetwork(validatedCellular))

        // Only DUN / VPN / no-internet candidates -> returns null (never picks DUN hotspot APN).
        assertNull(
            TetherXService.selectBestPhysicalNetworkKey(
                listOf(dunCellular, vpnTunnel, noInternet),
                activeNetworkKey = "cell-dun",
            ),
        )

        // Prefers validated network over unvalidated active network.
        assertEquals(
            "cell-5g",
            TetherXService.selectBestPhysicalNetworkKey(
                listOf(dunCellular, unvalidatedWifi, validatedCellular),
                activeNetworkKey = "wifi-unvalidated",
            ),
        )

        // When both Wi-Fi and Cellular are validated, prefers activeNetworkKey ("wifi-valid"),
        // and seamlessly fails over to "cell-5g" when Wi-Fi is lost.
        val multiCandidates = listOf(dunCellular, validatedCellular, validatedWifi)
        assertEquals(
            "wifi-valid",
            TetherXService.selectBestPhysicalNetworkKey(
                multiCandidates,
                activeNetworkKey = "wifi-valid",
            ),
        )
        assertEquals(
            "cell-5g",
            TetherXService.selectBestPhysicalNetworkKey(
                multiCandidates - validatedWifi,
                activeNetworkKey = "wifi-valid",
            ),
        )

        // When wireless tethering is active (cellularOnly = true), MUST lock strictly to
        // non-DUN cellular even when validated Wi-Fi is the active system network.
        assertEquals(
            "cell-5g",
            TetherXService.selectBestPhysicalNetworkKey(
                multiCandidates,
                activeNetworkKey = "wifi-valid",
                cellularOnly = true,
            ),
        )
        assertNull(
            TetherXService.selectBestPhysicalNetworkKey(
                listOf(validatedWifi, dunCellular),
                activeNetworkKey = "wifi-valid",
                cellularOnly = true,
            ),
        )
    }
}
