package dev.tetherx.app.net

import dev.tetherx.app.service.DeviceProfile
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

class HostBlocklistTest {
    @Test
    fun matchesHostAndEveryParentDomain() {
        val list = HostBlocklist.of(listOf("ads.com", "tracker.example.net"))
        assertTrue(list.matches("ads.com"))
        assertTrue(list.matches("b.ads.com"))
        assertTrue(list.matches("a.b.ads.com"))
        assertTrue(list.matches("A.B.ADS.COM."))
        assertTrue(list.matches("x.tracker.example.net"))
        assertFalse(list.matches("example.net"))
        assertFalse(list.matches("notads.com"))
        assertFalse(list.matches("ads.com.evil.org"))
        assertFalse(list.matches("com"))
        assertFalse(list.matches(""))
        assertFalse(list.matches(null))
        assertEquals(2, list.size)
    }

    @Test
    fun parsesHostsFileSyntaxAndDedupes() {
        val text = "# comment\n\n0.0.0.0 ads.example\n0.0.0.0 0.0.0.0\n127.0.0.1 localhost\n" +
            "ads.example\nPIXEL.Example.  # trailing\n"
        val list = HostBlocklist { text.byteInputStream() }
        list.loadBlocking()
        assertEquals(2, list.size)
        assertTrue(list.matches("ads.example"))
        assertTrue(list.matches("a.pixel.example"))
        assertFalse(list.matches("localhost"))
    }

    @Test
    fun loadsLazilyOffTheCallingThread() {
        val gate = CountDownLatch(1)
        val list = HostBlocklist {
            gate.await(5, TimeUnit.SECONDS)
            "slow.example\n".byteInputStream()
        }
        // First call must not block on the (slow) source; it reports no match while loading.
        val t0 = System.nanoTime()
        assertFalse(list.matches("slow.example"))
        assertTrue(System.nanoTime() - t0 < 1_000_000_000L)
        assertFalse(list.isLoaded)
        gate.countDown()
        val deadline = System.currentTimeMillis() + 5000
        while (!list.isLoaded && System.currentTimeMillis() < deadline) Thread.sleep(10)
        assertTrue(list.matches("slow.example"))
    }

    @Test
    fun missingSourceIsAnEmptyList() {
        val list = HostBlocklist { null }
        list.loadBlocking()
        assertTrue(list.isLoaded)
        assertFalse(list.matches("anything.com"))
    }

    @Test
    fun bundledAssetLoads() {
        val file = File("src/main/assets/blocklist/hosts.txt")
        if (!file.exists()) return // run from another working directory
        val list = HostBlocklist { file.inputStream() }
        list.loadBlocking()
        assertTrue("size=${list.size}", list.size > 1_000)
        assertTrue(list.matches("doubleclick.net"))
        assertTrue(list.matches("stats.g.doubleclick.net"))
        assertFalse(list.matches("wikipedia.org"))
    }

    @Test
    fun policyEngineDecisions() {
        val profiles = mapOf(
            "192.168.49.2" to DeviceProfile("192.168.49.2", blocked = true),
            "192.168.49.3" to DeviceProfile("192.168.49.3", dailyCapMb = 10),
            "192.168.49.4" to DeviceProfile("192.168.49.4", speedLimitKbps = 800),
        )
        var adBlock = true
        val used = mapOf("192.168.49.3" to 10L * 1024 * 1024)
        val engine = ProxyPolicyEngine(
            profiles = { profiles },
            todayBytes = { used[it] ?: 0L },
            adBlockEnabled = { adBlock },
            blocklist = HostBlocklist.of(listOf("ads.com")),
        )
        assertEquals(PolicyDecision.BLOCK_DEVICE, engine.decide("192.168.49.2", "example.com"))
        assertEquals(PolicyDecision.CAP_REACHED, engine.decide("192.168.49.3", "example.com"))
        assertEquals(PolicyDecision.ALLOW, engine.decide("192.168.49.4", "example.com"))
        assertEquals(PolicyDecision.BLOCK_HOST, engine.decide("192.168.49.4", "x.ads.com"))
        assertEquals(PolicyDecision.BLOCK_HOST, engine.decide("192.168.49.99", "ads.com"))
        assertEquals(PolicyDecision.ALLOW, engine.decide("192.168.49.99", null))
        adBlock = false
        assertEquals(PolicyDecision.ALLOW, engine.decide("192.168.49.4", "x.ads.com"))
        assertEquals(100_000L, engine.bytesPerSecondLimit("192.168.49.4"))
        assertEquals(0L, engine.bytesPerSecondLimit("192.168.49.2"))
        assertEquals(0L, engine.bytesPerSecondLimit("192.168.49.99"))
        // Just under the cap is still allowed.
        val engine2 = ProxyPolicyEngine({ profiles }, { 10L * 1024 * 1024 - 1 }, { false }, HostBlocklist.of(emptyList()))
        assertEquals(PolicyDecision.ALLOW, engine2.decide("192.168.49.3", "example.com"))
    }
}
