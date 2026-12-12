@file:OptIn(ExperimentalMaterial3Api::class)

package com.swapnil.pclink.ui

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.Logout
import androidx.compose.material.icons.automirrored.filled.VolumeDown
import androidx.compose.material.icons.automirrored.filled.VolumeOff
import androidx.compose.material.icons.automirrored.filled.VolumeUp
import androidx.compose.material.icons.filled.AcUnit
import androidx.compose.material.icons.filled.BatteryChargingFull
import androidx.compose.material.icons.filled.BatteryFull
import androidx.compose.material.icons.filled.Bedtime
import androidx.compose.material.icons.filled.Cancel
import androidx.compose.material.icons.filled.DesktopAccessDisabled
import androidx.compose.material.icons.filled.DesktopWindows
import androidx.compose.material.icons.filled.Laptop
import androidx.compose.material.icons.filled.Lock
import androidx.compose.material.icons.filled.LockOpen
import androidx.compose.material.icons.filled.MoreVert
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.PowerSettingsNew
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.RestartAlt
import androidx.compose.material.icons.filled.Search
import androidx.compose.material.icons.filled.SkipNext
import androidx.compose.material.icons.filled.SkipPrevious
import androidx.compose.material.icons.filled.WbSunny
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.fragment.app.FragmentActivity
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.LifecycleResumeEffect
import androidx.lifecycle.viewmodel.compose.viewModel
import com.swapnil.pclink.data.PcDevice
import com.swapnil.pclink.data.PcStatus
import com.swapnil.pclink.net.DiscoveredPc
import com.swapnil.pclink.net.PcClient
import com.swapnil.pclink.net.Route
import kotlinx.coroutines.flow.collectLatest

@Composable
fun PCLinkApp(vm: AppViewModel = viewModel()) {
    val snackbar = remember { SnackbarHostState() }
    LaunchedEffect(Unit) {
        vm.messages.collectLatest { snackbar.showSnackbar(it) }
    }
    val device = vm.selected
    if (device != null) {
        BackHandler { vm.select(null) }
        ControlScreen(vm, device, snackbar)
    } else {
        HomeScreen(vm, snackbar)
    }
}

// =========================================================================
// Home: paired PCs + add a PC
// =========================================================================
private data class PairTarget(val host: String, val port: Int, val name: String)

@Composable
private fun HomeScreen(vm: AppViewModel, snackbar: SnackbarHostState) {
    var pairTarget by remember { mutableStateOf<PairTarget?>(null) }
    var showManual by remember { mutableStateOf(false) }

    LaunchedEffect(Unit) {
        if (vm.devices.isEmpty()) vm.scan()
    }

    Scaffold(
        topBar = { TopAppBar(title = { Text("PC Link") }) },
        snackbarHost = { SnackbarHost(snackbar) },
    ) { padding ->
        LazyColumn(
            modifier = Modifier.fillMaxSize().padding(padding),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            if (vm.devices.isNotEmpty()) {
                item { SectionTitle("My PCs") }
                items(vm.devices, key = { it.pcId }) { d ->
                    PcRow(title = d.name, subtitle = d.host, onClick = { vm.select(d.pcId) })
                }
                item { Spacer(Modifier.height(8.dp)) }
            }
            item { SectionTitle("Add a PC") }
            item {
                Text(
                    "1. Run PC Link on your laptop (it sits in the system tray).\n" +
                        "2. Keep the phone and laptop on the same Wi-Fi.\n" +
                        "3. Tap your laptop below and enter the PIN it shows.",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            item {
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    Button(onClick = { vm.scan() }, enabled = !vm.scanning) {
                        if (vm.scanning) {
                            CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp)
                        } else {
                            Icon(Icons.Filled.Search, contentDescription = null, modifier = Modifier.size(18.dp))
                        }
                        Spacer(Modifier.width(8.dp))
                        Text(if (vm.scanning) "Scanning…" else "Scan network")
                    }
                    OutlinedButton(onClick = { showManual = true }) { Text("Enter IP") }
                }
            }
            val pairedIds = vm.devices.map { it.pcId }.toSet()
            items(vm.discovered, key = { "found-" + it.pcId }) { pc: DiscoveredPc ->
                PcRow(
                    title = pc.name,
                    subtitle = if (pc.pcId in pairedIds) "${pc.host} · paired (tap to pair again)" else "${pc.host} · tap to pair",
                    onClick = { pairTarget = PairTarget(pc.host, pc.port, pc.name) },
                )
            }
        }
    }

    if (showManual) {
        ManualDialog(
            onDismiss = { showManual = false },
            onConnect = { host, port ->
                showManual = false
                pairTarget = PairTarget(host, port, host)
            },
        )
    }
    pairTarget?.let { t ->
        PinDialog(t, vm, onDismiss = {
            pairTarget = null
            vm.clearPairError()
        })
    }
}

@Composable
private fun SectionTitle(text: String) {
    Text(text, style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.primary)
}

@Composable
private fun PcRow(title: String, subtitle: String, onClick: () -> Unit) {
    Card(onClick = onClick, modifier = Modifier.fillMaxWidth()) {
        Row(Modifier.padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
            Icon(Icons.Filled.Laptop, contentDescription = null, tint = MaterialTheme.colorScheme.primary)
            Spacer(Modifier.width(16.dp))
            Column {
                Text(title, style = MaterialTheme.typography.titleMedium)
                Text(subtitle, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
    }
}

@Composable
private fun ManualDialog(onDismiss: () -> Unit, onConnect: (String, Int) -> Unit) {
    var host by remember { mutableStateOf("") }
    var port by remember { mutableStateOf(PcClient.DEFAULT_PORT.toString()) }
    val portNum = port.toIntOrNull()
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Add PC by IP address") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("The IP is shown in the PC Link tray menu on the laptop.", style = MaterialTheme.typography.bodySmall)
                OutlinedTextField(
                    value = host,
                    onValueChange = { host = it.trim() },
                    label = { Text("IP address, e.g. 192.168.1.5") },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                )
                OutlinedTextField(
                    value = port,
                    onValueChange = { port = it.filter(Char::isDigit).take(5) },
                    label = { Text("Port") },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                )
            }
        },
        confirmButton = {
            TextButton(
                enabled = host.isNotBlank() && portNum != null && portNum in 1..65535,
                onClick = { onConnect(host, portNum ?: PcClient.DEFAULT_PORT) },
            ) { Text("Next") }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

@Composable
private fun PinDialog(target: PairTarget, vm: AppViewModel, onDismiss: () -> Unit) {
    var pin by remember { mutableStateOf("") }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Pair with ${target.name}") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("On the laptop, click the PC Link tray icon → \"Pair a new phone\", then type the 6-digit PIN it shows.")
                OutlinedTextField(
                    value = pin,
                    onValueChange = { pin = it.filter(Char::isDigit).take(6) },
                    label = { Text("PIN") },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.NumberPassword),
                )
                vm.pairError?.let {
                    Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                }
            }
        },
        confirmButton = {
            TextButton(
                enabled = pin.length == 6 && !vm.pairing,
                onClick = { vm.pair(target.host, target.port, pin) { onDismiss() } },
            ) { Text(if (vm.pairing) "Pairing…" else "Pair") }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

// =========================================================================
// Control screen
// =========================================================================
private data class Act(val id: String, val label: String, val icon: ImageVector)

private val POWER_ACTIONS = listOf(
    Act("lock", "Lock", Icons.Filled.Lock),
    Act("unlock", "Unlock", Icons.Filled.LockOpen),
    Act("display_off", "Display off", Icons.Filled.DesktopAccessDisabled),
    Act("display_on", "Display on", Icons.Filled.DesktopWindows),
    Act("sleep", "Sleep", Icons.Filled.Bedtime),
    Act("hibernate", "Hibernate", Icons.Filled.AcUnit),
    Act("wake", "Wake up", Icons.Filled.WbSunny),
    Act("restart", "Restart", Icons.Filled.RestartAlt),
    Act("shutdown", "Shut down", Icons.Filled.PowerSettingsNew),
    Act("logoff", "Sign out", Icons.AutoMirrored.Filled.Logout),
)

private val MEDIA_ACTIONS = listOf(
    Act("vol_down", "Volume −", Icons.AutoMirrored.Filled.VolumeDown),
    Act("mute", "Mute", Icons.AutoMirrored.Filled.VolumeOff),
    Act("vol_up", "Volume +", Icons.AutoMirrored.Filled.VolumeUp),
    Act("prev", "Previous", Icons.Filled.SkipPrevious),
    Act("play_pause", "Play/Pause", Icons.Filled.PlayArrow),
    Act("next", "Next", Icons.Filled.SkipNext),
)

@Composable
private fun ControlScreen(vm: AppViewModel, device: PcDevice, snackbar: SnackbarHostState) {
    var confirmAction by remember { mutableStateOf<String?>(null) }
    var menuOpen by remember { mutableStateOf(false) }
    var confirmForget by remember { mutableStateOf(false) }

    val activity = LocalContext.current as? FragmentActivity

    LifecycleResumeEffect(device.pcId) {
        vm.startPolling()
        onPauseOrDispose { vm.stopPolling() }
    }

    val online = vm.online
    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(device.name) },
                navigationIcon = {
                    IconButton(onClick = { vm.select(null) }) {
                        Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "All PCs")
                    }
                },
                actions = {
                    IconButton(onClick = { vm.refreshNow() }) {
                        Icon(Icons.Filled.Refresh, contentDescription = "Refresh")
                    }
                    IconButton(onClick = { menuOpen = true }) {
                        Icon(Icons.Filled.MoreVert, contentDescription = "More")
                    }
                    DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                        DropdownMenuItem(
                            text = { Text("Forget this PC") },
                            onClick = {
                                menuOpen = false
                                confirmForget = true
                            },
                        )
                    }
                },
            )
        },
        snackbarHost = { SnackbarHost(snackbar) },
    ) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            StatusCard(device, vm.status, online, vm.lastError, vm.route)

            if (online == false) {
                Button(
                    onClick = { vm.wake() },
                    enabled = vm.busyAction == null,
                    modifier = Modifier.fillMaxWidth().height(56.dp),
                ) {
                    Icon(Icons.Filled.WbSunny, contentDescription = null)
                    Spacer(Modifier.width(8.dp))
                    Text("Wake up PC")
                }
            }

            SectionTitle("Power")
            ActionGrid(
                actions = POWER_ACTIONS,
                busy = vm.busyAction,
                isEnabled = { a -> a.id == "wake" || online != false },
            ) { a ->
                when (a.id) {
                    "shutdown", "restart", "logoff" -> confirmAction = a.id
                    "wake" -> vm.wake()
                    "unlock" -> if (activity == null) {
                        vm.showMessage("Unlock isn't available on this phone.")
                    } else {
                        Auth.confirm(
                            activity,
                            title = "Unlock ${device.name}",
                            onSuccess = { vm.send("unlock") },
                            onError = { vm.showMessage(it) },
                        )
                    }
                    else -> vm.send(a.id)
                }
            }
            OutlinedButton(
                onClick = { vm.send("cancel_shutdown") },
                enabled = online != false && vm.busyAction == null,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Icon(Icons.Filled.Cancel, contentDescription = null, modifier = Modifier.size(18.dp))
                Spacer(Modifier.width(8.dp))
                Text("Cancel scheduled shutdown / restart")
            }

            SectionTitle("Volume & media")
            ActionGrid(
                actions = MEDIA_ACTIONS,
                busy = vm.busyAction,
                isEnabled = { online != false },
            ) { a -> vm.send(a.id) }
        }
    }

    confirmAction?.let { action ->
        PowerConfirmDialog(
            action = action,
            pcName = device.name,
            onDismiss = { confirmAction = null },
            onConfirm = { delaySec, force ->
                confirmAction = null
                vm.send(action, delaySec, force)
            },
        )
    }

    if (confirmForget) {
        AlertDialog(
            onDismissRequest = { confirmForget = false },
            title = { Text("Forget ${device.name}?") },
            text = { Text("This phone will be unpaired. You'll need a new PIN to connect again.") },
            confirmButton = {
                TextButton(onClick = {
                    confirmForget = false
                    vm.forget(device)
                }) { Text("Forget") }
            },
            dismissButton = { TextButton(onClick = { confirmForget = false }) { Text("Cancel") } },
        )
    }
}

@Composable
private fun StatusCard(device: PcDevice, status: PcStatus?, online: Boolean?, error: String?, route: Route?) {
    val dotColor = when (online) {
        true -> if (error == null) Color(0xFF16A34A) else Color(0xFFF59E0B)
        false -> Color(0xFFDC2626)
        null -> Color(0xFF9CA3AF)
    }
    Card(
        modifier = Modifier.fillMaxWidth(),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.secondaryContainer),
    ) {
        Column(Modifier.padding(20.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Box(Modifier.size(12.dp).background(dotColor, CircleShape))
                Spacer(Modifier.width(10.dp))
                Text(
                    status?.name ?: device.name,
                    style = MaterialTheme.typography.titleLarge,
                    fontWeight = FontWeight.SemiBold,
                )
            }
            val line = when {
                error != null -> error
                online == true && route == Route.INTERNET -> "Connected over the internet"
                online == true -> "Connected on the same network · ${status?.ip ?: device.host}"
                online == false -> "Not reachable: asleep, off, or not connected to the internet"
                else -> "Connecting to ${device.host}…"
            }
            Text(
                line,
                style = MaterialTheme.typography.bodyMedium,
                color = if (error != null) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSecondaryContainer,
            )
            if (status != null) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    val pct = status.batteryPercent
                    if (pct != null) {
                        Icon(
                            if (status.charging) Icons.Filled.BatteryChargingFull else Icons.Filled.BatteryFull,
                            contentDescription = null,
                            modifier = Modifier.size(18.dp),
                        )
                        Spacer(Modifier.width(4.dp))
                        Text("$pct%" + (if (status.charging) " · charging" else ""), style = MaterialTheme.typography.bodyMedium)
                        Spacer(Modifier.width(16.dp))
                    }
                    Text("Up ${formatUptime(status.uptimeSec)}", style = MaterialTheme.typography.bodyMedium)
                }
            }
        }
    }
}

private fun formatUptime(sec: Long): String {
    val d = sec / 86400
    val h = (sec % 86400) / 3600
    val m = (sec % 3600) / 60
    return when {
        d > 0 -> "${d}d ${h}h"
        h > 0 -> "${h}h ${m}m"
        else -> "${m}m"
    }
}

@Composable
private fun ActionGrid(
    actions: List<Act>,
    busy: String?,
    isEnabled: (Act) -> Boolean,
    onClick: (Act) -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        actions.chunked(3).forEach { row ->
            Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                row.forEach { a ->
                    Card(
                        onClick = { onClick(a) },
                        enabled = isEnabled(a) && busy == null,
                        modifier = Modifier.weight(1f).height(96.dp),
                    ) {
                        Column(
                            modifier = Modifier.fillMaxSize().padding(8.dp),
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.Center,
                        ) {
                            if (busy == a.id) {
                                CircularProgressIndicator(Modifier.size(26.dp), strokeWidth = 2.5.dp)
                            } else {
                                Icon(a.icon, contentDescription = null, modifier = Modifier.size(28.dp))
                            }
                            Spacer(Modifier.height(8.dp))
                            Text(a.label, style = MaterialTheme.typography.labelLarge, textAlign = TextAlign.Center)
                        }
                    }
                }
                repeat(3 - row.size) { Spacer(Modifier.weight(1f)) }
            }
        }
    }
}

@Composable
private fun PowerConfirmDialog(
    action: String,
    pcName: String,
    onDismiss: () -> Unit,
    onConfirm: (Int, Boolean) -> Unit,
) {
    val title = when (action) {
        "shutdown" -> "Shut down $pcName?"
        "restart" -> "Restart $pcName?"
        else -> "Sign out of $pcName?"
    }
    val delays = listOf(0 to "Now", 60 to "1 min", 300 to "5 min", 900 to "15 min", 1800 to "30 min", 3600 to "1 hour")
    val allowDelay = action != "logoff"
    var delaySec by remember { mutableIntStateOf(0) }
    var force by remember { mutableStateOf(false) }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                if (allowDelay) {
                    Text("When", style = MaterialTheme.typography.labelLarge)
                    delays.chunked(3).forEach { row ->
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            row.forEach { (sec, label) ->
                                FilterChip(
                                    selected = delaySec == sec,
                                    onClick = { delaySec = sec },
                                    label = { Text(label) },
                                )
                            }
                        }
                    }
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Checkbox(checked = force || delaySec > 0, onCheckedChange = { force = it }, enabled = delaySec == 0)
                        Text("Close open apps without asking", style = MaterialTheme.typography.bodyMedium)
                    }
                    if (delaySec > 0) {
                        Text(
                            "Windows closes apps automatically for timed shutdowns. You can cancel it from the app until then.",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    } else {
                        Text(
                            "Unsaved work may be lost.",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                } else {
                    Text("Open apps will be closed. Unsaved work may be lost.")
                }
            }
        },
        confirmButton = {
            TextButton(onClick = { onConfirm(if (allowDelay) delaySec else 0, force) }) {
                Text(
                    when (action) {
                        "shutdown" -> "Shut down"
                        "restart" -> "Restart"
                        else -> "Sign out"
                    }
                )
            }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}
