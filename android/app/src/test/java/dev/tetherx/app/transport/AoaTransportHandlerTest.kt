package dev.tetherx.app.transport

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.atomic.AtomicInteger

class AoaTransportHandlerTest {

    private data class FakeAccessory(
        val id: String,
        val manufacturer: String?,
        val model: String?,
        val version: String? = "1.0",
    )

    private class FakeAccessoryConnection(
        inboundBytes: ByteArray = ByteArray(0),
    ) : AccessoryConnection {
        val closeCount = AtomicInteger(0)
        val outbound = ByteArrayOutputStream()
        override val inputStream: InputStream = ByteArrayInputStream(inboundBytes)
        override val outputStream: OutputStream = outbound

        val isClosed: Boolean
            get() = closeCount.get() > 0

        override fun close() {
            closeCount.incrementAndGet()
        }
    }

    private class FakeAccessoryConnector(
        private val accessories: MutableList<FakeAccessory> = mutableListOf(),
    ) : AccessoryConnector<FakeAccessory> {
        val permitted = mutableSetOf<FakeAccessory>()
        val permissionRequests = mutableListOf<FakeAccessory>()
        val openCalls = mutableListOf<FakeAccessory>()
        val connectionsByAccessory = mutableMapOf<FakeAccessory, FakeAccessoryConnection?>()

        override fun listAccessories(): List<FakeAccessory> = accessories.toList()

        override fun describe(accessory: FakeAccessory): AccessoryDescriptor = AccessoryDescriptor(
            manufacturer = accessory.manufacturer,
            model = accessory.model,
            version = accessory.version,
        )

        override fun hasPermission(accessory: FakeAccessory): Boolean = accessory in permitted

        override fun requestPermission(accessory: FakeAccessory) {
            permissionRequests.add(accessory)
        }

        override fun openAccessory(accessory: FakeAccessory): AccessoryConnection? {
            openCalls.add(accessory)
            return connectionsByAccessory[accessory]
        }
    }

    @Test
    fun matchesExpectedManufacturerAndModelAndIgnoresOthers() {
        val otherMfg = FakeAccessory("1", "Acme", "TetherX Bridge")
        val otherModel = FakeAccessory("2", "TetherX", "Other Device")
        val nullFields = FakeAccessory("3", null, null)
        val matching = FakeAccessory("4", "TetherX", "TetherX Bridge")

        val conn = FakeAccessoryConnection()
        val connector = FakeAccessoryConnector(
            mutableListOf(otherMfg, otherModel, nullFields, matching),
        ).apply {
            permitted.add(otherMfg)
            permitted.add(otherModel)
            permitted.add(matching)
            connectionsByAccessory[matching] = conn
        }

        var attachedCount = 0
        val handler = AoaTransportHandler(
            connector = connector,
            onTransportAttached = { _, _ -> attachedCount++ },
        )

        assertFalse(handler.matchesFilter(otherMfg))
        assertFalse(handler.matchesFilter(otherModel))
        assertFalse(handler.matchesFilter(nullFields))
        assertTrue(handler.matchesFilter(matching))

        assertEquals(AttachResult.IGNORED_NON_MATCHING, handler.attachAccessory(otherMfg))
        assertEquals(AttachResult.IGNORED_NON_MATCHING, handler.attachAccessory(otherModel))
        assertEquals(AttachResult.IGNORED_NON_MATCHING, handler.attachAccessory(nullFields))
        assertEquals(0, attachedCount)
        assertTrue(connector.permissionRequests.isEmpty())
        assertTrue(connector.openCalls.isEmpty())

        assertEquals(AttachResult.ATTACHED, handler.scanAndAttach())
        assertEquals(1, attachedCount)
        assertEquals(listOf(matching), connector.openCalls)

        handler.close()
    }

    @Test
    fun requestsPermissionBeforeOpeningAndOpensWhenGranted() {
        val matching = FakeAccessory("1", "TetherX", "TetherX Bridge")
        val pfdConnection = FakeAccessoryConnection("from-host".encodeToByteArray())
        val connector = FakeAccessoryConnector(mutableListOf(matching)).apply {
            connectionsByAccessory[matching] = pfdConnection
        }

        val errors = mutableListOf<String>()
        var attachedInput: InputStream? = null
        var attachedOutput: OutputStream? = null
        val handler = AoaTransportHandler(
            connector = connector,
            onTransportAttached = { inp, out ->
                attachedInput = inp
                attachedOutput = out
            },
            onAccessoryError = { errors.add(it) },
        )

        // Initially unpermitted: requests permission and does not open.
        assertEquals(AttachResult.PERMISSION_REQUESTED, handler.scanAndAttach())
        assertEquals(listOf(matching), connector.permissionRequests)
        assertTrue(connector.openCalls.isEmpty())
        assertEquals(null, attachedInput)

        // Denied permission records an error and does not open.
        assertEquals(AttachResult.PERMISSION_DENIED, handler.handlePermissionResult(matching, granted = false))
        assertEquals(1, errors.size)
        assertTrue(connector.openCalls.isEmpty())

        // Granted permission opens accessory and attaches streams.
        connector.permitted.add(matching)
        assertEquals(AttachResult.ATTACHED, handler.handlePermissionResult(matching, granted = true))
        assertEquals(listOf(matching), connector.openCalls)

        val inp = attachedInput!!
        val out = attachedOutput!!
        assertEquals("from-host", inp.readBytes().decodeToString())
        val reply = "from-android".encodeToByteArray()
        out.write(reply, 0, reply.size)
        out.flush()
        assertArrayEquals(reply, pfdConnection.outbound.toByteArray())

        // Duplicate attach while active is a no-op.
        assertEquals(AttachResult.ALREADY_ATTACHED, handler.attachAccessory(matching))
        assertEquals(1, connector.openCalls.size)

        handler.close()
    }

    @Test
    fun opensDirectlyWhenAlreadyPermittedAndReportsOpenFailure() {
        val matching = FakeAccessory("1", "TetherX", "TetherX Bridge")
        val connector = FakeAccessoryConnector(mutableListOf(matching)).apply {
            permitted.add(matching)
            connectionsByAccessory[matching] = null // Simulate UsbManager.openAccessory returning null
        }

        val errors = mutableListOf<String>()
        var attached = 0
        val handler = AoaTransportHandler(
            connector = connector,
            onTransportAttached = { _, _ -> attached++ },
            onAccessoryError = { errors.add(it) },
        )

        assertEquals(AttachResult.OPEN_FAILED, handler.attachAccessory(matching))
        assertTrue(connector.permissionRequests.isEmpty())
        assertEquals(listOf(matching), connector.openCalls)
        assertEquals(0, attached)
        assertEquals(1, errors.size)

        // Now succeed when openAccessory returns a valid connection.
        val conn = FakeAccessoryConnection()
        connector.connectionsByAccessory[matching] = conn
        assertEquals(AttachResult.ATTACHED, handler.attachAccessory(matching))
        assertEquals(1, attached)
        assertFalse(conn.isClosed)

        handler.close()
        assertEquals(1, conn.closeCount.get())
    }

    @Test
    fun closeAndDetachAndStreamCloseReleaseUnderlyingDescriptorCleanly() {
        val matching = FakeAccessory("1", "TetherX", "TetherX Bridge")
        val unrelated = FakeAccessory("2", "Other", "Other")
        val firstConn = FakeAccessoryConnection()
        val secondConn = FakeAccessoryConnection()
        val connector = FakeAccessoryConnector(mutableListOf(matching)).apply {
            permitted.add(matching)
            connectionsByAccessory[matching] = firstConn
        }

        var latestInput: InputStream? = null
        val handler = AoaTransportHandler(
            connector = connector,
            onTransportAttached = { inp, _ -> latestInput = inp },
        )

        assertEquals(AttachResult.ATTACHED, handler.attachAccessory(matching))
        assertFalse(firstConn.isClosed)

        // Detaching an unrelated accessory leaves the active connection open.
        assertFalse(handler.handleAccessoryDetached(unrelated))
        assertFalse(firstConn.isClosed)

        // Detaching the active accessory closes its descriptor once.
        assertTrue(handler.handleAccessoryDetached(matching))
        assertEquals(1, firstConn.closeCount.get())
        assertFalse(handler.hasActiveConnection)

        // Idempotent close() does not double-close.
        handler.close()
        assertEquals(1, firstConn.closeCount.get())

        // Re-attaching after detach/close opens a fresh connection; closing the wrapped stream
        // (as SessionEngine.close() does) also closes the underlying descriptor cleanly.
        connector.connectionsByAccessory[matching] = secondConn
        assertEquals(AttachResult.ATTACHED, handler.attachAccessory(matching))
        assertTrue(handler.hasActiveConnection)
        assertFalse(secondConn.isClosed)

        latestInput!!.close()
        assertEquals(1, secondConn.closeCount.get())
        assertFalse(handler.hasActiveConnection)

        handler.close()
        assertEquals(1, secondConn.closeCount.get())
    }

    @Test
    fun scanAndAttachReturnsNoMatchingWhenEmptyAndIgnoresInvalidPermissionCallbacks() {
        val other = FakeAccessory("1", "Acme", "Other")
        val connector = FakeAccessoryConnector(mutableListOf())
        var attached = 0
        val errors = mutableListOf<String>()
        val handler = AoaTransportHandler(
            connector = connector,
            onTransportAttached = { _, _ -> attached++ },
            onAccessoryError = { errors.add(it) },
        )

        assertEquals(AttachResult.NO_MATCHING_ACCESSORY, handler.scanAndAttach())
        assertEquals(AttachResult.IGNORED_NON_MATCHING, handler.handlePermissionResult(null, granted = true))
        assertEquals(AttachResult.IGNORED_NON_MATCHING, handler.handlePermissionResult(other, granted = true))
        assertFalse(handler.handleAccessoryDetached(null))
        assertEquals(0, attached)
        assertTrue(errors.isEmpty())
    }
}
