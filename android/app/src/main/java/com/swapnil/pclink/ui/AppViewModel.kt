package com.swapnil.pclink.ui

import android.app.Application
import android.os.Build
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import com.swapnil.pclink.data.DeviceStore
import com.swapnil.pclink.data.PcDevice
import com.swapnil.pclink.data.PcStatus
import com.swapnil.pclink.net.Discovery
import com.swapnil.pclink.net.DiscoveredPc
import com.swapnil.pclink.net.PcApiException
import com.swapnil.pclink.net.PcClient
import com.swapnil.pclink.net.RelaySkippedException
import com.swapnil.pclink.net.Route
import com.swapnil.pclink.net.WakeOnLan
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

class AppViewModel(app: Application) : AndroidViewModel(app) {
    private val store = DeviceStore(app)

    var devices by mutableStateOf(store.load())
        private set
    var selectedId by mutableStateOf<String?>(null)
        private set
    var status by mutableStateOf<PcStatus?>(null)
        private set
    /** true = reachable, false = not reachable, null = still checking */
    var online by mutableStateOf<Boolean?>(null)
        private set
    var lastError by mutableStateOf<String?>(null)
        private set
    /** How the PC was last reached: local network or the internet relay. */
    var route by mutableStateOf<Route?>(null)
        private set
    var scanning by mutableStateOf(false)
        private set
    var discovered by mutableStateOf<List<DiscoveredPc>>(emptyList())
        private set
    var pairing by mutableStateOf(false)
        private set
    var pairError by mutableStateOf<String?>(null)
        private set
    var busyAction by mutableStateOf<String?>(null)
        private set

    /** One-off messages shown in a snackbar. */
    val messages = MutableSharedFlow<String>(extraBufferCapacity = 8)

    val selected: PcDevice?
        get() = devices.firstOrNull { it.pcId == selectedId }

    private var pollJob: Job? = null
    private var failures = 0
    private var lastRediscover = 0L
    private var lastRelayStatusAt = 0L

    init {
        if (devices.size == 1) selectedId = devices.first().pcId
    }

    // ---- navigation -------------------------------------------------------
    fun select(pcId: String?) {
        stopPolling()
        selectedId = pcId
        status = null
        online = null
        lastError = null
        route = null
        failures = 0
        lastRelayStatusAt = 0L
    }

    // ---- status polling ----------------------------------------------------
    fun startPolling() {
        pollJob?.cancel()
        pollJob = viewModelScope.launch {
            while (isActive) {
                refreshStatus()
                delay(3000L)
            }
        }
    }

    fun stopPolling() {
        pollJob?.cancel()
        pollJob = null
    }

    /** Re-check now, using the internet relay if needed. */
    fun refreshNow() {
        viewModelScope.launch { refreshStatus(force = true) }
    }

    /**
     * The local network is checked every few seconds (free). The internet relay has a
     * daily message limit, so over the internet the status is refreshed only every
     * 1-2 minutes, after commands, or when you tap refresh.
     */
    private suspend fun refreshStatus(force: Boolean = false) {
        val dev = selected ?: return
        val now = System.currentTimeMillis()
        val relayEvery = if (online == true && route == Route.INTERNET) 120_000L else 60_000L
        val allowRelay = force || now - lastRelayStatusAt > relayEvery
        try {
            val s = PcClient.status(dev, allowRelay)
            if (s.route == Route.INTERNET) lastRelayStatusAt = now
            status = s
            route = s.route
            online = true
            lastError = null
            failures = 0
            val macs = if (s.macs.isNotEmpty()) s.macs else dev.macs
            val relayUrl = s.relayUrl.ifBlank { dev.relayUrl }
            if (macs != dev.macs || s.name != dev.name || relayUrl != dev.relayUrl) {
                update(dev.copy(macs = macs, name = s.name, relayUrl = relayUrl))
            }
        } catch (e: RelaySkippedException) {
            // Not on the same network; saving the relay's quota until the next check.
            if (route != Route.INTERNET) markUnreachable(dev)
        } catch (e: PcApiException) {
            // The PC answered, but refused (e.g. this phone was unpaired on the PC).
            if (allowRelay) lastRelayStatusAt = now
            online = true
            status = null
            lastError = e.message
        } catch (e: Exception) {
            if (allowRelay) lastRelayStatusAt = now
            markUnreachable(dev, immediately = allowRelay)
        }
    }

    private suspend fun markUnreachable(dev: PcDevice, immediately: Boolean = false) {
        failures++
        if (failures >= 2 || immediately) {
            online = false
            status = null
            route = null
        }
        val now = System.currentTimeMillis()
        if (failures >= 2 && now - lastRediscover > 20_000) {
            lastRediscover = now
            rediscover(dev)
        }
    }

    /** The laptop's IP may change (DHCP). Find it again by its id. */
    private suspend fun rediscover(dev: PcDevice) {
        val found = try {
            Discovery.scan(getApplication<Application>(), 1500)
        } catch (e: Exception) {
            emptyList()
        }
        val match = found.firstOrNull { it.pcId == dev.pcId } ?: return
        if (match.host != dev.host || match.port != dev.port) {
            update(dev.copy(host = match.host, port = match.port))
            failures = 0
        }
    }

    private fun update(dev: PcDevice) {
        devices = devices.map { if (it.pcId == dev.pcId) dev else it }
        store.save(devices)
    }

    // ---- discovery & pairing ----------------------------------------------
    fun scan() {
        if (scanning) return
        scanning = true
        viewModelScope.launch {
            try {
                discovered = Discovery.scan(getApplication<Application>())
                if (discovered.isEmpty()) {
                    messages.tryEmit("No PCs found. Make sure PC Link is running on the laptop and both are on the same Wi-Fi.")
                }
            } catch (e: Exception) {
                messages.tryEmit("Scan failed: ${e.message}")
            } finally {
                scanning = false
            }
        }
    }

    fun clearPairError() {
        pairError = null
    }

    fun pair(host: String, port: Int, pin: String, onSuccess: () -> Unit) {
        if (pairing) return
        pairing = true
        pairError = null
        viewModelScope.launch {
            try {
                val dev = PcClient.pair(host.trim(), port, pin.trim(), phoneName())
                devices = devices.filter { it.pcId != dev.pcId } + dev
                store.save(devices)
                onSuccess()
                messages.tryEmit("Paired with ${dev.name}")
                select(dev.pcId)
            } catch (e: PcApiException) {
                pairError = e.message
            } catch (e: Exception) {
                pairError = "Couldn't reach $host:$port. Check that PC Link is running and the firewall allows it."
            } finally {
                pairing = false
            }
        }
    }

    fun forget(dev: PcDevice) {
        viewModelScope.launch {
            try {
                PcClient.unpair(dev)
            } catch (e: Exception) {
                // PC offline: it can be removed from the tray menu later
            }
        }
        devices = devices.filter { it.pcId != dev.pcId }
        store.save(devices)
        select(null)
        messages.tryEmit("Removed ${dev.name}")
    }

    // ---- commands -------------------------------------------------------------
    fun send(action: String, delaySec: Int = 0, force: Boolean = false) {
        val dev = selected ?: return
        if (busyAction != null) return
        busyAction = action
        viewModelScope.launch {
            try {
                val (reply, via) = PcClient.command(dev, action, delaySec, force)
                route = via
                online = true
                messages.tryEmit(doneMessage(action, delaySec, reply))
                if (action in GOES_OFFLINE) {
                    delay(4000)
                    refreshStatus(force = true)
                }
            } catch (e: PcApiException) {
                messages.tryEmit(e.message ?: "The PC refused the command")
            } catch (e: Exception) {
                messages.tryEmit("Couldn't reach ${dev.name}")
            } finally {
                busyAction = null
            }
        }
    }

    fun wake() {
        val dev = selected ?: return
        if (busyAction != null) return
        busyAction = "wake"
        viewModelScope.launch {
            try {
                if (dev.macs.isEmpty()) {
                    messages.tryEmit("This PC's network address isn't known yet. Connect to it once while it's awake.")
                    return@launch
                }
                val sent = WakeOnLan.wake(getApplication<Application>(), dev.macs, dev.host)
                messages.tryEmit(
                    if (sent > 0) "Wake signal sent. If the phone is on the same network as the PC, it should be back in a few seconds."
                    else "Couldn't send the wake signal. Wake only works on the same network as the PC."
                )
                failures = 0
            } finally {
                busyAction = null
            }
        }
    }

    fun showMessage(text: String) {
        messages.tryEmit(text)
    }

    private fun doneMessage(action: String, delaySec: Int, reply: String): String {
        val whenText = if (delaySec > 0) " in ${formatDelay(delaySec)}" else ""
        return when (action) {
            "lock" -> "PC locked"
            "unlock" -> "Unlocking the PC"
            "display_off" -> "Display turned off"
            "display_on" -> "Display turned on"
            "sleep" -> "PC is going to sleep"
            "hibernate" -> "PC is hibernating"
            "shutdown" -> "PC will shut down$whenText"
            "restart" -> "PC will restart$whenText"
            "logoff" -> "Signing out of the PC"
            "cancel_shutdown" -> "Scheduled shutdown/restart cancelled"
            else -> reply
        }
    }

    private fun phoneName(): String {
        val maker = Build.MANUFACTURER.replaceFirstChar { it.uppercase() }
        val model = Build.MODEL
        return if (model.startsWith(maker, ignoreCase = true)) model else "$maker $model"
    }

    companion object {
        val GOES_OFFLINE = setOf("sleep", "hibernate", "shutdown", "restart")

        fun formatDelay(sec: Int): String = when {
            sec >= 3600 && sec % 3600 == 0 -> "${sec / 3600} h"
            sec >= 60 -> "${sec / 60} min"
            else -> "$sec s"
        }
    }
}
