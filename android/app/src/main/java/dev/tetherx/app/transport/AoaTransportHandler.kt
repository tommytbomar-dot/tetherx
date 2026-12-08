package dev.tetherx.app.transport

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.hardware.usb.UsbAccessory
import android.hardware.usb.UsbManager
import android.os.Build
import android.os.ParcelFileDescriptor
import androidx.core.content.IntentCompat
import java.io.Closeable
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.FilterInputStream
import java.io.FilterOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.atomic.AtomicBoolean

/** Metadata identifying a USB accessory for AOA filter matching. */
data class AccessoryDescriptor(
    val manufacturer: String?,
    val model: String?,
    val version: String? = null,
)

/** Open bidirectional stream session backed by an Android USB accessory descriptor. */
interface AccessoryConnection : Closeable {
    val inputStream: InputStream
    val outputStream: OutputStream
}

/** Testable seam abstracting `UsbManager` accessory enumeration, permission, and open. */
interface AccessoryConnector<A : Any> {
    fun listAccessories(): List<A>
    fun describe(accessory: A): AccessoryDescriptor
    fun hasPermission(accessory: A): Boolean
    fun requestPermission(accessory: A)
    fun openAccessory(accessory: A): AccessoryConnection?
    fun isSameAccessory(first: A, second: A): Boolean = first == second
}

enum class AttachResult {
    ATTACHED,
    ALREADY_ATTACHED,
    PERMISSION_REQUESTED,
    PERMISSION_DENIED,
    OPEN_FAILED,
    IGNORED_NON_MATCHING,
    NO_MATCHING_ACCESSORY,
}

/**
 * Manages USB Android Open Accessory (AOA) attachment, permission requests, stream wrapping,
 * and `ParcelFileDescriptor` lifecycle cleanup on detach or session close.
 */
class AoaTransportHandler<A : Any>(
    private val connector: AccessoryConnector<A>,
    private val onTransportAttached: (InputStream, OutputStream) -> Unit,
    private val onAccessoryError: (String) -> Unit = {},
) : Closeable {

    companion object {
        const val EXPECTED_MANUFACTURER = "TetherX"
        const val EXPECTED_MODEL = "TetherX Bridge"
        const val ACTION_USB_PERMISSION = "dev.tetherx.app.action.USB_PERMISSION"

        fun matchesDescriptor(descriptor: AccessoryDescriptor): Boolean =
            descriptor.manufacturer == EXPECTED_MANUFACTURER &&
                descriptor.model == EXPECTED_MODEL

        fun forAndroid(
            context: Context,
            usbManager: UsbManager,
            onTransportAttached: (InputStream, OutputStream) -> Unit,
            onAccessoryError: (String) -> Unit = {},
        ): AoaTransportHandler<UsbAccessory> = AoaTransportHandler(
            connector = AndroidAccessoryConnector(context, usbManager),
            onTransportAttached = onTransportAttached,
            onAccessoryError = onAccessoryError,
        )

        fun broadcastIntentFilter(): IntentFilter = IntentFilter().apply {
            addAction(ACTION_USB_PERMISSION)
            addAction(UsbManager.ACTION_USB_ACCESSORY_DETACHED)
        }

        fun createBroadcastReceiver(
            handler: AoaTransportHandler<UsbAccessory>,
        ): BroadcastReceiver = object : BroadcastReceiver() {
            override fun onReceive(context: Context?, intent: Intent?) {
                if (intent == null) return
                val accessory = IntentCompat.getParcelableExtra(
                    intent,
                    UsbManager.EXTRA_ACCESSORY,
                    UsbAccessory::class.java,
                )
                when (intent.action) {
                    ACTION_USB_PERMISSION -> {
                        val granted = intent.getBooleanExtra(UsbManager.EXTRA_PERMISSION_GRANTED, false)
                        handler.handlePermissionResult(accessory, granted)
                    }

                    UsbManager.ACTION_USB_ACCESSORY_DETACHED -> {
                        handler.handleAccessoryDetached(accessory)
                    }
                }
            }
        }
    }

    private val lock = Any()
    private var activeAccessory: A? = null
    private var activeConnection: AccessoryConnection? = null
    private var pendingPermissionAccessory: A? = null

    val hasActiveConnection: Boolean
        get() = synchronized(lock) { activeConnection != null }

    fun matchesFilter(accessory: A): Boolean =
        matchesDescriptor(connector.describe(accessory))

    /** Scans connected accessories and attaches the first matching TetherX AOA accessory. */
    fun scanAndAttach(): AttachResult {
        val matching = connector.listAccessories().firstOrNull(::matchesFilter)
            ?: return AttachResult.NO_MATCHING_ACCESSORY
        return attachAccessory(matching)
    }

    /** Attaches [accessory] if it matches the TetherX filter, requesting USB permission if needed. */
    fun attachAccessory(accessory: A): AttachResult {
        if (!matchesFilter(accessory)) {
            return AttachResult.IGNORED_NON_MATCHING
        }

        synchronized(lock) {
            val current = activeAccessory
            if (current != null && activeConnection != null && connector.isSameAccessory(current, accessory)) {
                return AttachResult.ALREADY_ATTACHED
            }
        }

        if (!connector.hasPermission(accessory)) {
            synchronized(lock) {
                pendingPermissionAccessory = accessory
            }
            connector.requestPermission(accessory)
            return AttachResult.PERMISSION_REQUESTED
        }

        return openAndAttach(accessory)
    }

    /** Handles the result from an `ACTION_USB_PERMISSION` broadcast. */
    fun handlePermissionResult(accessory: A?, granted: Boolean): AttachResult {
        if (accessory == null || !matchesFilter(accessory)) {
            return AttachResult.IGNORED_NON_MATCHING
        }

        synchronized(lock) {
            val pending = pendingPermissionAccessory
            if (pending != null && connector.isSameAccessory(pending, accessory)) {
                pendingPermissionAccessory = null
            }
        }

        if (!granted) {
            onAccessoryError("USB accessory permission denied")
            return AttachResult.PERMISSION_DENIED
        }

        return openAndAttach(accessory)
    }

    /** Releases the active descriptor if [accessory] was detached. */
    fun handleAccessoryDetached(accessory: A?): Boolean {
        if (accessory == null) return false

        val toClose: AccessoryConnection? = synchronized(lock) {
            val pending = pendingPermissionAccessory
            if (pending != null && connector.isSameAccessory(pending, accessory)) {
                pendingPermissionAccessory = null
            }
            val current = activeAccessory
            if (current != null && connector.isSameAccessory(current, accessory)) {
                val conn = activeConnection
                activeAccessory = null
                activeConnection = null
                conn
            } else {
                null
            }
        }

        if (toClose != null) {
            runCatching { toClose.close() }
            return true
        }
        return false
    }

    /** Closes any active accessory descriptor and clears pending state. */
    override fun close() {
        val toClose: AccessoryConnection? = synchronized(lock) {
            pendingPermissionAccessory = null
            activeAccessory = null
            val conn = activeConnection
            activeConnection = null
            conn
        }
        if (toClose != null) {
            runCatching { toClose.close() }
        }
    }

    private fun openAndAttach(accessory: A): AttachResult {
        synchronized(lock) {
            val current = activeAccessory
            if (current != null && activeConnection != null && connector.isSameAccessory(current, accessory)) {
                return AttachResult.ALREADY_ATTACHED
            }
        }

        val opened = runCatching { connector.openAccessory(accessory) }
        val connection = opened.getOrNull()
        if (connection == null) {
            val detail = opened.exceptionOrNull()?.message
            onAccessoryError(
                if (detail.isNullOrBlank()) {
                    "Failed to open USB accessory"
                } else {
                    "Failed to open USB accessory: $detail"
                },
            )
            return AttachResult.OPEN_FAILED
        }

        val previousConnection: AccessoryConnection? = synchronized(lock) {
            val prev = activeConnection
            activeAccessory = accessory
            activeConnection = connection
            pendingPermissionAccessory = null
            prev
        }
        if (previousConnection != null && previousConnection !== connection) {
            runCatching { previousConnection.close() }
        }

        val streamClosed = AtomicBoolean(false)
        val releaseOnce = {
            if (streamClosed.compareAndSet(false, true)) {
                releaseConnection(connection)
            }
        }

        val wrappedIn = ConnectionClosingInputStream(connection.inputStream, releaseOnce)
        val wrappedOut = ConnectionClosingOutputStream(connection.outputStream, releaseOnce)

        try {
            onTransportAttached(wrappedIn, wrappedOut)
        } catch (t: Throwable) {
            releaseOnce()
            onAccessoryError(t.message ?: "Failed to attach AOA transport")
            return AttachResult.OPEN_FAILED
        }
        return AttachResult.ATTACHED
    }

    private fun releaseConnection(connection: AccessoryConnection) {
        synchronized(lock) {
            if (activeConnection === connection) {
                activeConnection = null
                activeAccessory = null
            }
        }
        runCatching { connection.close() }
    }

    private class ConnectionClosingInputStream(
        delegate: InputStream,
        private val onClose: () -> Unit,
    ) : FilterInputStream(delegate) {
        override fun read(b: ByteArray, off: Int, len: Int): Int = `in`.read(b, off, len)

        override fun close() {
            try {
                super.close()
            } finally {
                onClose()
            }
        }
    }

    private class ConnectionClosingOutputStream(
        delegate: OutputStream,
        private val onClose: () -> Unit,
    ) : FilterOutputStream(delegate) {
        override fun write(b: ByteArray, off: Int, len: Int) {
            out.write(b, off, len)
        }

        override fun close() {
            try {
                super.close()
            } finally {
                onClose()
            }
        }
    }
}

/** Android `UsbManager` implementation of [AccessoryConnector]. */
class AndroidAccessoryConnector(
    private val context: Context,
    private val usbManager: UsbManager,
    private val permissionAction: String = AoaTransportHandler.ACTION_USB_PERMISSION,
) : AccessoryConnector<UsbAccessory> {

    override fun listAccessories(): List<UsbAccessory> =
        usbManager.accessoryList?.toList().orEmpty()

    override fun describe(accessory: UsbAccessory): AccessoryDescriptor =
        AccessoryDescriptor(
            manufacturer = accessory.manufacturer,
            model = accessory.model,
            version = accessory.version,
        )

    override fun hasPermission(accessory: UsbAccessory): Boolean =
        usbManager.hasPermission(accessory)

    override fun requestPermission(accessory: UsbAccessory) {
        val intent = Intent(permissionAction).setPackage(context.packageName)
        val flags = PendingIntent.FLAG_UPDATE_CURRENT or
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) PendingIntent.FLAG_MUTABLE else 0
        val pendingIntent = PendingIntent.getBroadcast(context, 0, intent, flags)
        usbManager.requestPermission(accessory, pendingIntent)
    }

    override fun openAccessory(accessory: UsbAccessory): AccessoryConnection? {
        val pfd = usbManager.openAccessory(accessory) ?: return null
        return ParcelFileDescriptorConnection(pfd)
    }

    private class ParcelFileDescriptorConnection(
        private val pfd: ParcelFileDescriptor,
    ) : AccessoryConnection {
        private val closed = AtomicBoolean(false)
        override val inputStream: InputStream = FileInputStream(pfd.fileDescriptor)
        override val outputStream: OutputStream = FileOutputStream(pfd.fileDescriptor)

        override fun close() {
            if (closed.compareAndSet(false, true)) {
                runCatching { pfd.close() }
            }
        }
    }
}
