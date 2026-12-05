package com.swapnil.pclink.data

import android.content.Context
import com.swapnil.pclink.net.Relay
import com.swapnil.pclink.net.Route
import org.json.JSONArray
import org.json.JSONObject

/** A laptop this phone is paired with. */
data class PcDevice(
    val pcId: String,
    val name: String,
    val host: String,
    val port: Int,
    val deviceId: String,
    val token: String,
    val macs: List<String>,
    val relayUrl: String = Relay.DEFAULT_URL,
) {
    fun toJson(): JSONObject = JSONObject().apply {
        put("pcId", pcId)
        put("name", name)
        put("host", host)
        put("port", port)
        put("deviceId", deviceId)
        put("token", token)
        put("macs", JSONArray(macs))
        put("relayUrl", relayUrl)
    }

    companion object {
        fun fromJson(o: JSONObject): PcDevice {
            val arr = o.optJSONArray("macs") ?: JSONArray()
            return PcDevice(
                pcId = o.getString("pcId"),
                name = o.getString("name"),
                host = o.getString("host"),
                port = o.getInt("port"),
                deviceId = o.getString("deviceId"),
                token = o.getString("token"),
                macs = (0 until arr.length()).map { arr.getString(it) },
                relayUrl = o.optString("relayUrl", Relay.DEFAULT_URL),
            )
        }
    }
}

/** Live status reported by the PC. */
data class PcStatus(
    val name: String,
    val ip: String,
    val batteryPercent: Int?,
    val charging: Boolean,
    val uptimeSec: Long,
    val macs: List<String>,
    val relayUrl: String,
    val route: Route,
)

/** Stores paired PCs in SharedPreferences. */
class DeviceStore(context: Context) {
    private val prefs = context.getSharedPreferences("pclink", Context.MODE_PRIVATE)

    fun load(): List<PcDevice> {
        val raw = prefs.getString(KEY, null) ?: return emptyList()
        return try {
            val arr = JSONArray(raw)
            (0 until arr.length()).map { PcDevice.fromJson(arr.getJSONObject(it)) }
        } catch (e: Exception) {
            emptyList()
        }
    }

    fun save(devices: List<PcDevice>) {
        val arr = JSONArray()
        devices.forEach { arr.put(it.toJson()) }
        prefs.edit().putString(KEY, arr.toString()).apply()
    }

    private companion object {
        const val KEY = "devices"
    }
}
