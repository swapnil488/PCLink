package com.swapnil.pclink.net

import com.swapnil.pclink.data.PcDevice
import com.swapnil.pclink.data.PcStatus
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL
import java.security.SecureRandom
import java.util.concurrent.ConcurrentHashMap
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

class PcApiException(message: String, val code: Int = 0) : Exception(message)

/** Thrown when the internet relay was deliberately not tried (to save its daily quota). */
class RelaySkippedException : IOException("Relay not tried")

/** How the phone reached the PC. */
enum class Route { LAN, INTERNET }

/**
 * Talks to the PC Link companion on the laptop.
 * Tries the local network first; if the laptop isn't reachable there, goes through
 * the internet relay. Every request is signed with HMAC-SHA256 (per-phone secret,
 * timestamp and one-time nonce) so nobody else can send commands.
 */
object PcClient {
    const val DEFAULT_PORT = 47821
    private const val TIMEOUT_MS = 6000
    private const val LAN_CONNECT_TIMEOUT_MS = 1500
    private const val LAN_RETRY_AFTER_MS = 20_000L
    private val random = SecureRandom()
    private val lanFailedAt = ConcurrentHashMap<String, Long>()

    suspend fun pair(host: String, port: Int, pin: String, phoneName: String): PcDevice =
        withContext(Dispatchers.IO) {
            val body = JSONObject().put("pin", pin).put("device_name", phoneName).toString()
            val r = request(host, port, "POST", "/pair", body, null, TIMEOUT_MS)
            PcDevice(
                pcId = r.getString("pc_id"),
                name = r.optString("pc_name", host),
                host = host,
                port = r.optInt("port", port),
                deviceId = r.getString("device_id"),
                token = r.getString("token"),
                macs = r.optJSONArray("macs").toStringList(),
                relayUrl = r.optString("relay_url", Relay.DEFAULT_URL),
            )
        }

    suspend fun info(host: String, port: Int): JSONObject = withContext(Dispatchers.IO) {
        request(host, port, "GET", "/info", null, null, TIMEOUT_MS)
    }

    suspend fun status(device: PcDevice, allowRelay: Boolean = true): PcStatus = withContext(Dispatchers.IO) {
        val (r, route) = authed(device, "GET", "/status", null, allowRelay)
        val battery = r.optJSONObject("battery")
        PcStatus(
            name = r.optString("name", device.name),
            ip = r.optString("ip", device.host),
            batteryPercent = battery?.optInt("percent"),
            charging = battery?.optBoolean("charging") ?: false,
            uptimeSec = r.optLong("uptime_s", 0L),
            macs = r.optJSONArray("macs").toStringList(),
            relayUrl = r.optString("relay_url", ""),
            route = route,
        )
    }

    suspend fun command(device: PcDevice, action: String, delaySec: Int = 0, force: Boolean = false): Pair<String, Route> =
        withContext(Dispatchers.IO) {
            val body = JSONObject()
                .put("action", action)
                .put("delay", delaySec)
                .put("force", force)
                .toString()
            val (r, route) = authed(device, "POST", "/command", body, true)
            r.optString("message", "OK") to route
        }

    suspend fun unpair(device: PcDevice) = withContext(Dispatchers.IO) {
        authed(device, "POST", "/unpair", "{}", true)
    }

    /** Local network first, then the internet relay. */
    private fun authed(device: PcDevice, method: String, path: String, body: String?, allowRelay: Boolean): Pair<JSONObject, Route> {
        val now = System.currentTimeMillis()
        if (now - (lanFailedAt[device.pcId] ?: 0L) > LAN_RETRY_AFTER_MS) {
            try {
                val r = request(device.host, device.port, method, path, body, device, LAN_CONNECT_TIMEOUT_MS)
                lanFailedAt.remove(device.pcId)
                return r to Route.LAN
            } catch (e: PcApiException) {
                throw e // the PC answered on the LAN; don't try the relay
            } catch (e: IOException) {
                lanFailedAt[device.pcId] = now
            }
        }
        if (!allowRelay) throw RelaySkippedException()
        val bytes = (body ?: "").toByteArray(Charsets.UTF_8)
        val r = Relay.call(device, method, path, body ?: "", signedHeaders(device, method, path, bytes))
        return r to Route.INTERNET
    }

    private fun signedHeaders(device: PcDevice, method: String, path: String, body: ByteArray): Map<String, String> {
        val ts = System.currentTimeMillis().toString()
        val nonce = randomHex(16)
        return mapOf(
            "X-Device-Id" to device.deviceId,
            "X-Timestamp" to ts,
            "X-Nonce" to nonce,
            "X-Signature" to sign(device.token, method, path, ts, nonce, body),
            "Content-Type" to "application/json",
        )
    }

    private fun request(
        host: String,
        port: Int,
        method: String,
        path: String,
        body: String?,
        auth: PcDevice?,
        connectTimeoutMs: Int,
    ): JSONObject {
        val conn = URL("http://$host:$port$path").openConnection() as HttpURLConnection
        try {
            conn.requestMethod = method
            conn.connectTimeout = connectTimeoutMs
            conn.readTimeout = TIMEOUT_MS
            conn.useCaches = false
            val bytes = (body ?: "").toByteArray(Charsets.UTF_8)
            if (auth != null) {
                signedHeaders(auth, method, path, bytes).forEach { (k, v) -> conn.setRequestProperty(k, v) }
            }
            if (body != null) {
                conn.doOutput = true
                conn.setRequestProperty("Content-Type", "application/json")
                conn.setFixedLengthStreamingMode(bytes.size)
                conn.outputStream.use { it.write(bytes) }
            }
            val code = conn.responseCode
            val stream = if (code in 200..299) conn.inputStream else conn.errorStream
            val text = stream?.bufferedReader()?.use { it.readText() } ?: ""
            val json = try {
                JSONObject(text)
            } catch (e: Exception) {
                JSONObject()
            }
            if (code !in 200..299) {
                throw PcApiException(json.optString("error", "PC answered with HTTP $code"), code)
            }
            return json
        } finally {
            conn.disconnect()
        }
    }

    private fun sign(token: String, method: String, path: String, ts: String, nonce: String, body: ByteArray): String {
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(token.toByteArray(Charsets.UTF_8), "HmacSHA256"))
        mac.update("$method\n$path\n$ts\n$nonce\n".toByteArray(Charsets.UTF_8))
        mac.update(body)
        return mac.doFinal().toHex()
    }

    private fun randomHex(bytes: Int): String {
        val b = ByteArray(bytes)
        random.nextBytes(b)
        return b.toHex()
    }

    private fun ByteArray.toHex(): String = joinToString("") { "%02x".format(it.toInt() and 0xFF) }

    private fun JSONArray?.toStringList(): List<String> {
        if (this == null) return emptyList()
        return (0 until length()).map { getString(it) }
    }
}
