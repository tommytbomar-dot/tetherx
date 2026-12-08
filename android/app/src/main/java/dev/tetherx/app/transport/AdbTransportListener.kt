package dev.tetherx.app.transport

import android.net.LocalServerSocket
import android.net.LocalSocket
import java.io.Closeable
import java.io.FilterInputStream
import java.io.FilterOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference

/**
 * Listens on Android's abstract Unix domain socket (`localabstract:tetherx`) for ADB
 * smart-socket connections from the TetherX host daemon.
 */
class AdbTransportListener(
    private val onClientConnected: (InputStream, OutputStream) -> Unit,
    private val socketName: String = DEFAULT_SOCKET_NAME,
    private val serverSocketFactory: (String) -> AbstractServerSocket = ::defaultServerSocket,
) {
    constructor(onClientConnected: (InputStream, OutputStream) -> Unit) : this(
        onClientConnected = onClientConnected,
        socketName = DEFAULT_SOCKET_NAME,
    )

    interface AbstractClientSocket : Closeable {
        val inputStream: InputStream
        val outputStream: OutputStream
    }

    interface AbstractServerSocket : Closeable {
        @Throws(IOException::class)
        fun accept(): AbstractClientSocket
    }

    companion object {
        const val DEFAULT_SOCKET_NAME = "tetherx"

        fun defaultServerSocket(name: String): AbstractServerSocket {
            val server = LocalServerSocket(name)
            return object : AbstractServerSocket {
                override fun accept(): AbstractClientSocket {
                    val client: LocalSocket = server.accept()
                    runCatching {
                        client.soTimeout = 0
                        client.receiveBufferSize = 1024 * 1024
                        client.sendBufferSize = 1024 * 1024
                    }
                    return object : AbstractClientSocket {
                        override val inputStream: InputStream = client.inputStream
                        override val outputStream: OutputStream = client.outputStream
                        override fun close() {
                            runCatching { client.shutdownInput() }
                            runCatching { client.shutdownOutput() }
                            client.close()
                        }
                    }
                }

                override fun close() {
                    server.close()
                }
            }
        }
    }

    private val running = AtomicBoolean(false)
    private val serverRef = AtomicReference<AbstractServerSocket?>(null)

    @Volatile
    private var acceptThread: Thread? = null

    val isRunning: Boolean
        get() = running.get()

    fun start() {
        if (!running.compareAndSet(false, true)) return
        val server = try {
            serverSocketFactory(socketName)
        } catch (t: Throwable) {
            running.set(false)
            throw t
        }
        serverRef.set(server)

        acceptThread = Thread({
            acceptLoop(server)
        }, "tx-adb-listener-$socketName").apply {
            isDaemon = true
            start()
        }
    }

    private fun acceptLoop(server: AbstractServerSocket) {
        try {
            while (running.get()) {
                val client = try {
                    server.accept()
                } catch (_: IOException) {
                    if (!running.get()) break
                    continue
                }
                val wrappedIn = SocketClosingInputStream(client.inputStream, client)
                val wrappedOut = SocketClosingOutputStream(client.outputStream, client)
                try {
                    onClientConnected(wrappedIn, wrappedOut)
                } catch (_: Throwable) {
                    runCatching { client.close() }
                }
            }
        } finally {
            running.set(false)
            serverRef.compareAndSet(server, null)
            runCatching { server.close() }
        }
    }

    fun stop() {
        running.set(false)
        serverRef.getAndSet(null)?.let { server ->
            runCatching { server.close() }
        }
        val thread = acceptThread
        acceptThread = null
        if (thread != null && thread !== Thread.currentThread()) {
            thread.interrupt()
            runCatching { thread.join(1_000L) }
        }
    }

    private class SocketClosingInputStream(
        delegate: InputStream,
        private val socket: Closeable,
    ) : FilterInputStream(delegate) {
        override fun read(b: ByteArray, off: Int, len: Int): Int = `in`.read(b, off, len)

        override fun close() {
            try {
                super.close()
            } finally {
                runCatching { socket.close() }
            }
        }
    }

    private class SocketClosingOutputStream(
        delegate: OutputStream,
        private val socket: Closeable,
    ) : FilterOutputStream(delegate) {
        override fun write(b: ByteArray, off: Int, len: Int) {
            out.write(b, off, len)
        }

        override fun close() {
            try {
                super.close()
            } finally {
                runCatching { socket.close() }
            }
        }
    }
}
