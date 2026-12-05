package com.swapnil.pclink.net

import com.swapnil.pclink.data.PcDevice
import com.swapnil.pclink.data.PcStatus
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.URL
import java.security.SecureRandom
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

class PcApiException(message: String, val code: Int = 0) : Exception(message)

/**
 * Talks to the PC Link companion running on the laptop.
 * Every request after pairing is signed with HMAC-SHA256 (per-phone secret,
 * timestamp and one-time nonce) so nobody else on the network can send commands.
 */
object PcClient {
    const val DEFAULT_PORT = 47821
    private const val TIMEOUT_MS = 6000
    private val random = SecureRandom()

    suspend fun pair(host: String, port: Int, pin: String, phoneName: String): PcDevice =
        withContext(Dispatchers.IO) {
            val body = JSONObject().put("pin", pin).put("device_name", phoneName).toString()
            val r = request(host, port, "POST", "/pair", body, null)
            PcDevice(
                pcId = r.getString("pc_id"),
                name = r.optString("pc_name", host),
                host = host,
                port = r.optInt("port", port),
                deviceId = r.getString("device_id"),
                token = r.getString("token"),
                macs = r.optJSONArray("macs").toStringList(),
            )
        }

    suspend fun info(host: String, port: Int): JSONObject = withContext(Dispatchers.IO) {
        request(host, port, "GET", "/info", null, null)
    }

    suspend fun status(device: PcDevice): PcStatus = withContext(Dispatchers.IO) {
        val r = request(device.host, device.port, "GET", "/status", null, device)
        val battery = r.optJSONObject("battery")
        PcStatus(
            name = r.optString("name", device.name),
            ip = r.optString("ip", device.host),
            batteryPercent = battery?.optInt("percent"),
            charging = battery?.optBoolean("charging") ?: false,
            uptimeSec = r.optLong("uptime_s", 0L),
            macs = r.optJSONArray("macs").toStringList(),
        )
    }

    suspend fun command(device: PcDevice, action: String, delaySec: Int = 0, force: Boolean = false): String =
        withContext(Dispatchers.IO) {
            val body = JSONObject()
                .put("action", action)
                .put("delay", delaySec)
                .put("force", force)
                .toString()
            request(device.host, device.port, "POST", "/command", body, device).optString("message", "OK")
        }

    suspend fun unpair(device: PcDevice) = withContext(Dispatchers.IO) {
        request(device.host, device.port, "POST", "/unpair", "{}", device)
    }

    private fun request(
        host: String,
        port: Int,
        method: String,
        path: String,
        body: String?,
        auth: PcDevice?,
    ): JSONObject {
        val conn = URL("http://$host:$port$path").openConnection() as HttpURLConnection
        try {
            conn.requestMethod = method
            conn.connectTimeout = TIMEOUT_MS
            conn.readTimeout = TIMEOUT_MS
            conn.useCaches = false
            val bytes = (body ?: "").toByteArray(Charsets.UTF_8)
            if (auth != null) {
                val ts = System.currentTimeMillis().toString()
                val nonce = randomHex(16)
                conn.setRequestProperty("X-Device-Id", auth.deviceId)
                conn.setRequestProperty("X-Timestamp", ts)
                conn.setRequestProperty("X-Nonce", nonce)
                conn.setRequestProperty("X-Signature", sign(auth.token, method, path, ts, nonce, bytes))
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
