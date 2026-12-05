package com.swapnil.pclink.net

import com.swapnil.pclink.data.PcDevice
import org.json.JSONObject
import java.io.IOException
import java.net.HttpURLConnection
import java.net.SocketTimeoutException
import java.net.URL
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.Base64
import javax.crypto.Cipher
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

/**
 * Reaches the PC over the internet when the phone and laptop are on different
 * networks. Both connect out to a public ntfy server (https://ntfy.sh by default).
 *
 * Topics and the AES-256-GCM key are derived from this phone's pairing secret, and
 * the request inside is the normal signed request, so the relay can't read, forge
 * or replay anything. Must match pc-windows/relay.go.
 */
object Relay {
    const val DEFAULT_URL = "https://ntfy.sh"
    private const val REPLY_TIMEOUT_MS = 15_000L
    private val random = SecureRandom()

    private fun sha256(s: String): ByteArray =
        MessageDigest.getInstance("SHA-256").digest(s.toByteArray(Charsets.UTF_8))

    private fun ByteArray.toHex(): String = joinToString("") { "%02x".format(it.toInt() and 0xFF) }

    fun key(token: String): ByteArray = sha256("pclink-relay-key-v1|$token")

    /** side = "pc" (requests to the PC) or "phone" (replies to the phone). */
    fun topic(token: String, side: String): String =
        "pclink_" + sha256("pclink-relay-topic-v1|$side|$token").copyOf(16).toHex()

    fun seal(key: ByteArray, plain: ByteArray): String {
        val iv = ByteArray(12).also { random.nextBytes(it) }
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.ENCRYPT_MODE, SecretKeySpec(key, "AES"), GCMParameterSpec(128, iv))
        return Base64.getEncoder().encodeToString(iv + c.doFinal(plain))
    }

    fun open(key: ByteArray, msg: String): ByteArray {
        val d = Base64.getDecoder().decode(msg.trim())
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.DECRYPT_MODE, SecretKeySpec(key, "AES"), GCMParameterSpec(128, d, 0, 12))
        return c.doFinal(d, 12, d.size - 12)
    }

    private fun randomHex(bytes: Int): String {
        val b = ByteArray(bytes)
        random.nextBytes(b)
        return b.toHex()
    }

    /** Sends one signed request through the relay and waits for the PC's reply. Blocking. */
    fun call(device: PcDevice, method: String, path: String, body: String, headers: Map<String, String>): JSONObject {
        val base = device.relayUrl.ifBlank { DEFAULT_URL }.trimEnd('/')
        val key = key(device.token)
        val id = randomHex(8)
        val envelope = JSONObject()
            .put("id", id)
            .put("method", method)
            .put("path", path)
            .put("headers", JSONObject(headers))
            .put("body", body)

        // Subscribe to our reply topic first, so the reply can't be missed.
        val sub = URL("$base/${topic(device.token, "phone")}/json").openConnection() as HttpURLConnection
        sub.connectTimeout = 8000
        sub.readTimeout = REPLY_TIMEOUT_MS.toInt()
        try {
            val code = sub.responseCode
            if (code == 429) throw PcApiException(LIMIT_MESSAGE, 429)
            if (code != 200) throw IOException("Relay answered HTTP $code")
            val reader = sub.inputStream.bufferedReader()
            reader.readLine() // "open" event: subscription is live

            publish(base, topic(device.token, "pc"), seal(key, envelope.toString().toByteArray(Charsets.UTF_8)))

            val deadline = System.currentTimeMillis() + REPLY_TIMEOUT_MS
            while (System.currentTimeMillis() < deadline) {
                val line = (try {
                    reader.readLine()
                } catch (e: SocketTimeoutException) {
                    null
                }) ?: break
                val m = try {
                    JSONObject(line)
                } catch (e: Exception) {
                    continue
                }
                if (m.optString("event") != "message") continue
                val reply = try {
                    JSONObject(String(open(key, m.optString("message")), Charsets.UTF_8))
                } catch (e: Exception) {
                    continue
                }
                if (reply.optString("id") != id) continue
                val status = reply.optInt("status")
                val json = try {
                    JSONObject(reply.optString("body"))
                } catch (e: Exception) {
                    JSONObject()
                }
                if (status !in 200..299) {
                    throw PcApiException(json.optString("error", "PC answered with HTTP $status"), status)
                }
                return json
            }
            throw IOException("The PC didn't answer over the internet")
        } finally {
            sub.disconnect()
        }
    }

    private fun publish(base: String, topic: String, message: String) {
        val conn = URL("$base/$topic").openConnection() as HttpURLConnection
        try {
            conn.requestMethod = "POST"
            conn.connectTimeout = 8000
            conn.readTimeout = 8000
            conn.doOutput = true
            val bytes = message.toByteArray(Charsets.UTF_8)
            conn.setFixedLengthStreamingMode(bytes.size)
            conn.outputStream.use { it.write(bytes) }
            val code = conn.responseCode
            if (code == 429) throw PcApiException(LIMIT_MESSAGE, 429)
            if (code !in 200..299) throw IOException("Relay answered HTTP $code")
        } finally {
            conn.disconnect()
        }
    }

    private const val LIMIT_MESSAGE =
        "The free internet relay's daily limit was reached. It resets tomorrow; on the same Wi-Fi it still works."
}
