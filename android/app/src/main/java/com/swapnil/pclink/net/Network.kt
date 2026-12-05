package com.swapnil.pclink.net

import android.content.Context
import android.net.ConnectivityManager
import android.net.wifi.WifiManager
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONObject
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.Inet4Address
import java.net.InetAddress
import java.net.SocketTimeoutException
import java.nio.ByteBuffer

data class DiscoveredPc(val pcId: String, val name: String, val host: String, val port: Int)

object NetUtils {
    /** Broadcast addresses of the phone's current network, plus 255.255.255.255. */
    fun broadcastAddresses(context: Context): List<InetAddress> {
        val result = LinkedHashSet<InetAddress>()
        try {
            val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
            val lp = cm.getLinkProperties(cm.activeNetwork)
            lp?.linkAddresses?.forEach { la ->
                val addr = la.address
                if (addr is Inet4Address) {
                    val prefix = la.prefixLength
                    val ip = ByteBuffer.wrap(addr.address).int
                    val mask = if (prefix == 0) 0 else (-1 shl (32 - prefix))
                    val bcast = ip or mask.inv()
                    result.add(InetAddress.getByAddress(ByteBuffer.allocate(4).putInt(bcast).array()))
                }
            }
        } catch (e: Exception) {
            // fall back to the global broadcast below
        }
        result.add(InetAddress.getByAddress(byteArrayOf(-1, -1, -1, -1)))
        return result.toList()
    }

    /** a.b.c.255 for a known IPv4 host (covers the common /24 home network). */
    fun slash24Broadcast(host: String): InetAddress? {
        val parts = host.split(".")
        if (parts.size != 4) return null
        val bytes = ByteArray(4)
        for (i in 0 until 3) {
            val v = parts[i].toIntOrNull() ?: return null
            bytes[i] = v.toByte()
        }
        bytes[3] = -1
        return InetAddress.getByAddress(bytes)
    }
}

/** Finds PCs running PC Link on the local network by UDP broadcast. */
object Discovery {
    const val PORT = 47820
    private val MAGIC = "PCLINK_DISCOVER".toByteArray()

    suspend fun scan(context: Context, timeoutMs: Long = 2000): List<DiscoveredPc> = withContext(Dispatchers.IO) {
        val found = LinkedHashMap<String, DiscoveredPc>()
        val wifi = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager
        val lock = wifi.createMulticastLock("pclink-discovery")
        lock.setReferenceCounted(false)
        lock.acquire()
        try {
            DatagramSocket().use { socket ->
                socket.broadcast = true
                socket.soTimeout = 250
                val targets = NetUtils.broadcastAddresses(context)
                repeat(2) {
                    for (t in targets) {
                        try {
                            socket.send(DatagramPacket(MAGIC, MAGIC.size, t, PORT))
                        } catch (e: Exception) {
                            // some interfaces refuse broadcast; try the others
                        }
                    }
                }
                val deadline = System.currentTimeMillis() + timeoutMs
                val buf = ByteArray(2048)
                while (System.currentTimeMillis() < deadline) {
                    val packet = DatagramPacket(buf, buf.size)
                    try {
                        socket.receive(packet)
                    } catch (e: SocketTimeoutException) {
                        continue
                    }
                    try {
                        val o = JSONObject(String(packet.data, 0, packet.length, Charsets.UTF_8))
                        val host = packet.address?.hostAddress
                        if (o.optString("app") == "pclink" && host != null) {
                            val id = o.getString("id")
                            found[id] = DiscoveredPc(id, o.optString("name", host), host, o.optInt("port", PcClient.DEFAULT_PORT))
                        }
                    } catch (e: Exception) {
                        // not a PC Link reply
                    }
                }
            }
        } finally {
            lock.release()
        }
        found.values.toList()
    }
}

/** Sends Wake-on-LAN magic packets to wake a sleeping / shut-down PC. */
object WakeOnLan {
    suspend fun wake(context: Context, macs: List<String>, lastHost: String?): Int = withContext(Dispatchers.IO) {
        val targets = LinkedHashSet<InetAddress>(NetUtils.broadcastAddresses(context))
        if (lastHost != null) {
            NetUtils.slash24Broadcast(lastHost)?.let { targets.add(it) }
        }
        var sent = 0
        DatagramSocket().use { socket ->
            socket.broadcast = true
            for (mac in macs) {
                val packet = magicPacket(mac) ?: continue
                repeat(3) {
                    for (t in targets) {
                        for (port in intArrayOf(9, 7)) {
                            try {
                                socket.send(DatagramPacket(packet, packet.size, t, port))
                                sent++
                            } catch (e: Exception) {
                                // keep trying the other targets
                            }
                        }
                    }
                }
            }
        }
        sent
    }

    fun magicPacket(mac: String): ByteArray? {
        val hex = mac.replace(Regex("[^0-9A-Fa-f]"), "")
        if (hex.length != 12) return null
        val macBytes = ByteArray(6) { i -> hex.substring(i * 2, i * 2 + 2).toInt(16).toByte() }
        val packet = ByteArray(6 + 16 * 6)
        for (i in 0 until 6) packet[i] = 0xFF.toByte()
        for (i in 0 until 16) System.arraycopy(macBytes, 0, packet, 6 + i * 6, 6)
        return packet
    }
}
