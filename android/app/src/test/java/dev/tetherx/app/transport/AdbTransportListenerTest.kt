package dev.tetherx.app.transport

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

class AdbTransportListenerTest {

    @Test
    fun acceptsConnectionsWrapsCloseAndStopsCleanly() {
        val pendingClients = ArrayBlockingQueue<AdbTransportListener.AbstractClientSocket>(4)
        val serverClosed = AtomicBoolean(false)
        val clientClosed = AtomicBoolean(false)
        val acceptStarts = AtomicInteger(0)
        val connectedLatch = CountDownLatch(1)
        val capturedPayload = StringBuilder()

        val fakeClient = object : AdbTransportListener.AbstractClientSocket {
            override val inputStream: InputStream = ByteArrayInputStream("hello-adb".encodeToByteArray())
            override val outputStream: OutputStream = ByteArrayOutputStream()

            override fun close() {
                clientClosed.set(true)
            }
        }
        pendingClients.add(fakeClient)

        val fakeServer = object : AdbTransportListener.AbstractServerSocket {
            override fun accept(): AdbTransportListener.AbstractClientSocket {
                if (serverClosed.get()) throw IOException("closed")
                val client = pendingClients.poll(2, TimeUnit.SECONDS)
                if (client == null || serverClosed.get()) {
                    throw IOException("closed")
                }
                return client
            }

            override fun close() {
                serverClosed.set(true)
                // Wake poll if blocked in accept()
                pendingClients.offer(fakeClient)
            }
        }

        val listener = AdbTransportListener(
            onClientConnected = { inp, out ->
                capturedPayload.append(inp.readBytes().decodeToString())
                out.write("ack".encodeToByteArray())
                out.close()
                connectedLatch.countDown()
            },
            socketName = "tetherx",
            serverSocketFactory = { name ->
                assertEquals("tetherx", name)
                acceptStarts.incrementAndGet()
                fakeServer
            },
        )

        listener.start()
        listener.start() // Idempotent second start
        assertTrue(listener.isRunning)
        assertEquals(1, acceptStarts.get())

        assertTrue(connectedLatch.await(2, TimeUnit.SECONDS))
        assertEquals("hello-adb", capturedPayload.toString())
        assertTrue(clientClosed.get())

        listener.stop()
        assertFalse(listener.isRunning)
        assertTrue(serverClosed.get())
    }
}
