import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import Omamox 1.0

Item {
    id: root

    property var vm: App.selectedVm
    property int activeTab: 0 // 0=Terminal, 1=Desktop, 2=Snapshots, 3=Overview
    property bool agentDrawerOpen: false
    property int currentTermIdx: -1
    property string lastHostId: App.activeHostId
    property string connectedDesktopVm: ""
    property string lastVmName: ""
    property string lastVmState: ""
    property string lastVmInstanceRun: ""

    signal requestSaveAsTemplate(string vmName)
    signal requestDeleteVm(string vmName, bool running)

    readonly property bool isRunning: vm.state === "running" || vm.state === "starting"
    readonly property bool isPaused: vm.state === "paused"
    readonly property bool isLocalHost: App.activeHost.isLocal === true

    ListModel {
        id: termVmsModel
    }

    function vmDisplayIp() {
        if (vm.tailscale_dns && vm.tailscale_dns.length > 0) return vm.tailscale_dns
        if (vm.tailscale_ip && vm.tailscale_ip.length > 0) return vm.tailscale_ip
        if (vm.network_mode === "bridge" && vm.guest_ips && vm.guest_ips.length > 0) return vm.guest_ips[0]
        if (vm.ssh_port && vm.ssh_port > 0) return "127.0.0.1:" + vm.ssh_port
        return "no IP"
    }

    function currentTerm() {
        return currentTermIdx >= 0 ? termRepeater.itemAt(currentTermIdx) : null
    }

    function findTermIndex(name) {
        if (!name) return -1
        for (var i = 0; i < termVmsModel.count; ++i) {
            if (termVmsModel.get(i).vmName === name) return i
        }
        return -1
    }

    function ensureTerminalForVm(name) {
        if (!name) return
        var idx = findTermIndex(name)
        if (idx < 0) {
            termVmsModel.append({ vmName: name })
            idx = termVmsModel.count - 1
        }
        currentTermIdx = idx
    }

    function syncDesktopConnection(forceReconnect) {
        if (activeTab === 1 && vm && vm.name && isRunning) {
            if (forceReconnect || connectedDesktopVm !== vm.name || desktopView.backend === "idle") {
                connectedDesktopVm = vm.name
                desktopView.start(App.desktopSpec(vm.name))
            }
            desktopView.forceActiveFocus()
        } else if (connectedDesktopVm.length > 0 && (activeTab !== 1 || !isRunning || !vm || vm.name !== connectedDesktopVm)) {
            connectedDesktopVm = ""
            desktopView.stop()
        }
    }

    onActiveTabChanged: {
        syncDesktopConnection(false)
        if (activeTab === 0) {
            var t = currentTerm()
            if (t) t.forceActiveFocus()
        }
    }

    function closeTerminalForVm(targetName) {
        for (var i = termVmsModel.count - 1; i >= 0; --i) {
            if (!targetName || termVmsModel.get(i).vmName === targetName) {
                var item = termRepeater.itemAt(i)
                if (item) item.stop()
                termVmsModel.remove(i)
            }
        }
        if (!targetName || connectedDesktopVm === targetName) {
            connectedDesktopVm = ""
            desktopView.stop()
        }
        currentTermIdx = findTermIndex((vm && vm.name) ? vm.name : "")
    }

    function applyStartupTab() {
        if (!vm || !vm.name) return
        if (App.startupTab === "screen") {
            activeTab = 1
            App.consumeStartupTab()
        } else if (App.startupTab === "terminal") {
            activeTab = 0
            App.consumeStartupTab()
        }
    }

    function syncAgentVm() {
        AgentChat.setActiveVm(vm || ({}), App.activeHost || ({}))
    }

    Component.onCompleted: {
        syncAgentVm()
        applyStartupTab()
    }

    Shortcut {
        sequences: ["Ctrl+Shift+A"]
        enabled: root.visible
        onActivated: {
            root.agentDrawerOpen = !root.agentDrawerOpen
            if (root.agentDrawerOpen) {
                agentDrawer.focusInput()
            }
        }
    }

    Shortcut {
        sequences: ["Ctrl+Shift+S"]
        enabled: root.visible && Boolean(vm && vm.name)
        onActivated: {
            root.activeTab = 2
            App.refreshSnapshots(vm.name)
        }
    }

    Shortcut {
        sequences: ["Ctrl+Shift+I"]
        enabled: root.visible && Boolean(vm && vm.name)
        onActivated: root.activeTab = 3
    }

    Shortcut {
        sequences: ["Ctrl+Shift+P"]
        enabled: root.visible && root.isRunning && Boolean(vm && vm.name)
        onActivated: App.takeScreenshot(vm.name)
    }

    Shortcut {
        sequences: ["Ctrl+Shift+R"]
        enabled: root.visible && root.isRunning && Boolean(vm && vm.name)
        onActivated: App.toggleRecording(vm.name)
    }

    Connections {
        target: App
        function onSelectedVmChanged() {
            var name = (vm && vm.name) ? vm.name : ""
            var state = (vm && vm.state) ? vm.state : ""
            var runKey = (vm && vm.started_at) ? String(vm.started_at) : ((vm && vm.pid) ? String(vm.pid) : "")
            var sameVm = (name.length > 0 && name === lastVmName)
            var becameRunning = sameVm && state === "running" && lastVmState !== "running"
            var restarted = sameVm && state === "running" && runKey.length > 0 && lastVmInstanceRun.length > 0 && runKey !== lastVmInstanceRun
            lastVmName = name
            lastVmState = state
            lastVmInstanceRun = runKey

            syncAgentVm()
            applyStartupTab()
            currentTermIdx = findTermIndex(name)
            if (name.length > 0 && isRunning) {
                if (currentTermIdx < 0) {
                    ensureTerminalForVm(name)
                } else if (becameRunning || restarted) {
                    var t = currentTerm()
                    if (t && !t.running) {
                        t.reconnect()
                    }
                }
            }
            syncDesktopConnection(becameRunning || restarted)
        }
        function onStartupOptionsChanged() {
            applyStartupTab()
        }
        function onVmDeleted(name) {
            closeTerminalForVm(name)
            AgentChat.clearSessionForVm(name)
        }
        function onHostsChanged() {
            syncAgentVm()
            if (lastHostId !== App.activeHostId) {
                lastHostId = App.activeHostId
                closeTerminalForVm("")
            }
        }
    }

    component KeyValue: Item {
        property string label: ""
        property string value: ""

        Layout.fillWidth: true
        implicitHeight: 38

        Text {
            anchors.verticalCenter: parent.verticalCenter
            width: 112
            text: parent.label
            font.family: Theme.uiFont
            font.pixelSize: 12
            color: Theme.muted
            elide: Text.ElideRight
        }

        Text {
            anchors.verticalCenter: parent.verticalCenter
            anchors.left: parent.left
            anchors.leftMargin: 120
            anchors.right: parent.right
            text: parent.value
            font.family: Theme.monoFont
            font.pixelSize: 12
            color: Theme.foreground
            elide: Text.ElideRight
        }

        OmDivider {
            anchors.left: parent.left
            anchors.right: parent.right
            anchors.bottom: parent.bottom
        }
    }

    component CommandRow: Item {
        id: commandRow

        property string label: ""
        property string command: ""

        Layout.fillWidth: true
        implicitHeight: 42

        RowLayout {
            anchors.fill: parent
            spacing: 8

            Text {
                Layout.preferredWidth: 112
                text: commandRow.label
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
            }

            Text {
                Layout.fillWidth: true
                text: commandRow.command
                font.family: Theme.monoFont
                font.pixelSize: 12
                color: Theme.foreground
                elide: Text.ElideMiddle
            }

            OmButton {
                text: "Copy"
                variant: "ghost"
                muted: true
                compact: true
                onClicked: App.copyToClipboard(commandRow.command)
            }
        }

        OmDivider {
            anchors.left: parent.left
            anchors.right: parent.right
            anchors.bottom: parent.bottom
        }
    }

    OmMenu {
        id: termMenu

        OmMenuItem {
            text: "Copy"
            onTriggered: if (root.currentTerm()) root.currentTerm().copySelection()
        }
        OmMenuItem {
            text: "Paste"
            onTriggered: if (root.currentTerm()) root.currentTerm().pasteClipboard()
        }
        OmMenuSeparator {}
        OmMenuItem {
            text: "Reconnect"
            onTriggered: if (root.currentTerm()) root.currentTerm().reconnect()
        }
    }

    ColumnLayout {
        anchors.fill: parent
        spacing: 0

        // Header: identity on the left, Terminal | Desktop switcher in the middle, Stop/Start + overflow menu on the right
        Item {
            Layout.fillWidth: true
            implicitHeight: 48

            RowLayout {
                id: identity
                anchors.left: parent.left
                anchors.leftMargin: 18
                anchors.right: viewTabs.left
                anchors.rightMargin: 16
                anchors.verticalCenter: parent.verticalCenter
                spacing: 10

                OmDot {
                    id: statusDot
                    implicitWidth: 8
                    implicitHeight: 8
                    status: vm.state || "stopped"
                }

                Text {
                    Layout.maximumWidth: 240
                    text: vm.name || ""
                    font.family: Theme.uiFont
                    font.pixelSize: 15
                    font.weight: Font.DemiBold
                    color: Theme.foreground
                    elide: Text.ElideRight
                }

                Text {
                    visible: statusDot.status !== "running"
                    text: statusDot.status
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    font.weight: Font.Medium
                    color: statusDot.tone
                }

                OmBadge {
                    visible: vm.ephemeral === true
                    text: "scratch"
                }

                Text {
                    Layout.fillWidth: true
                    Layout.leftMargin: 2
                    font.family: Theme.monoFont
                    font.pixelSize: 12
                    color: Theme.muted
                    elide: Text.ElideRight
                    text: {
                        var parts = []
                        if (vm.vcpus) parts.push(vm.vcpus + " vCPU")
                        if (vm.memory_mb) {
                            parts.push(vm.memory_mb >= 1024 ? (Math.round(vm.memory_mb / 102.4) / 10) + " GB"
                                                            : vm.memory_mb + " MB")
                        }
                        parts.push(root.vmDisplayIp())
                        return parts.join(" · ")
                    }
                }
            }

            OmSegmentedControl {
                id: viewTabs
                anchors.verticalCenter: parent.verticalCenter
                x: Math.min(Math.max((parent.width - width) / 2, identity.x + identity.implicitWidth + 16),
                            headerActions.x - width - 16)
                compact: true
                model: [
                    { value: 0, label: "Terminal" },
                    { value: 1, label: "Screen" }
                ]
                value: root.activeTab <= 1 ? root.activeTab : -1
                onActivated: function(tab) {
                    root.activeTab = tab
                }
            }

            RowLayout {
                id: headerActions
                anchors.right: parent.right
                anchors.rightMargin: 12
                anchors.verticalCenter: parent.verticalCenter
                spacing: 8

                OmButton {
                    visible: App.recording
                    text: "● Rec"
                    destructive: true
                    compact: true
                    tip: "Stop recording"
                    onClicked: App.toggleRecording(vm.name)
                }

                OmButton {
                    text: "Agent"
                    glyph: "sparkle"
                    variant: root.agentDrawerOpen ? "default" : "ghost"
                    muted: !root.agentDrawerOpen
                    compact: true
                    tip: "Toggle Agent Chat (Ctrl+Shift+A)"
                    onClicked: {
                        root.agentDrawerOpen = !root.agentDrawerOpen
                        if (root.agentDrawerOpen) {
                            agentDrawer.focusInput()
                        }
                    }
                }

                OmButton {
                    text: root.isRunning ? "Stop" : (root.isPaused ? "Resume" : "Start")
                    variant: root.isRunning ? "default" : "primary"
                    compact: true
                    onClicked: {
                        if (root.isRunning) App.stopVm(vm.name, false)
                        else if (root.isPaused) App.resumeVm(vm.name)
                        else App.startVm(vm.name)
                    }
                }

                OmButton {
                    glyph: "more"
                    variant: "ghost"
                    compact: true
                    down: pressed || moreMenu.visible
                    tip: "More actions"
                    onClicked: moreMenu.visible ? moreMenu.close() : moreMenu.open()

                    OmMenu {
                        id: moreMenu
                        x: parent.width - width
                        y: parent.height + 6
                        closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutsideParent

                        OmMenuItem {
                            text: App.snapshots.length > 0 ? ("Snapshots (" + App.snapshots.length + ")") : "Snapshots"
                            shortcut: "Ctrl+Shift+S"
                            onTriggered: {
                                root.activeTab = 2
                                if (vm && vm.name) App.refreshSnapshots(vm.name)
                            }
                        }
                        OmMenuItem {
                            text: "Overview"
                            shortcut: "Ctrl+Shift+I"
                            onTriggered: root.activeTab = 3
                        }
                        OmMenuSeparator {}
                        OmMenuItem {
                            text: "Take Screenshot"
                            shortcut: "Ctrl+Shift+P"
                            enabled: root.isRunning
                            onTriggered: App.takeScreenshot(vm.name)
                        }
                        OmMenuItem {
                            text: App.recording ? "Stop Recording" : "Record Video"
                            shortcut: "Ctrl+Shift+R"
                            enabled: root.isRunning
                            onTriggered: App.toggleRecording(vm.name)
                        }
                        OmMenuSeparator {}
                        OmMenuItem {
                            text: "Restart"
                            enabled: root.isRunning
                            onTriggered: App.restartVm(vm.name)
                        }
                        OmMenuItem {
                            text: root.isPaused ? "Resume" : "Pause"
                            enabled: root.isRunning || root.isPaused
                            onTriggered: root.isPaused ? App.resumeVm(vm.name) : App.pauseVm(vm.name)
                        }
                        OmMenuItem {
                            text: "Save as Template…"
                            onTriggered: root.requestSaveAsTemplate(vm.name)
                        }
                        OmMenuSeparator {}
                        OmMenuItem {
                            text: "Delete VM…"
                            destructive: true
                            onTriggered: root.requestDeleteVm(vm.name, root.isRunning || root.isPaused)
                        }
                    }
                }
            }

            OmDivider {
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.bottom: parent.bottom
            }
        }

        RowLayout {
            Layout.fillWidth: true
            Layout.fillHeight: true
            spacing: 0

            StackLayout {
                Layout.fillWidth: true
                Layout.fillHeight: true
                currentIndex: root.activeTab

            // TAB 0: Native Embedded Terminal (libghostty-vt + PTY, auto-falls back to Serial if SSH can't connect)
            Item {
                Item {
                    anchors.fill: parent
                    anchors.leftMargin: 10
                    anchors.topMargin: 6
                    visible: root.currentTermIdx >= 0

                    Repeater {
                        id: termRepeater
                        model: termVmsModel
                        delegate: TerminalView {
                            id: termView
                            required property int index
                            required property string vmName

                            property string activeMode: "ssh"
                            property double sessionStartedAt: 0

                            anchors.fill: parent
                            visible: index === root.currentTermIdx && vmName === (root.vm.name || "")

                            fontFamily: Theme.monoFont
                            fontSize: 13
                            backgroundColor: Theme.background
                            foregroundColor: Theme.foreground
                            cursorColor: Theme.accent
                            selectionColor: Qt.alpha(Theme.accent, 0.35)
                            ansiPalette: Theme.ansiPalette

                            function connectSerial(reason) {
                                activeMode = "serial"
                                var serialSpec = App.terminalCommand(vmName, "serial")
                                if (serialSpec.error && serialSpec.error.length > 0) {
                                    writeStatusLine("\r\n\x1b[1;33m● " + serialSpec.error + "\x1b[0m")
                                    return
                                }
                                if (reason && reason.length > 0) {
                                    writeStatusLine("\r\n\x1b[2m" + reason + "\x1b[0m\r\n")
                                }
                                sessionStartedAt = Date.now()
                                start(serialSpec.program, serialSpec.args)
                                if (root.activeTab === 0 && visible) {
                                    forceActiveFocus()
                                }
                            }

                            function reconnect() {
                                activeMode = "ssh"
                                var spec = App.terminalCommand(vmName, "ssh")
                                if (spec.error && spec.error.length > 0) {
                                    clear()
                                    connectSerial(spec.error + " — falling back to serial console…")
                                    return
                                }
                                sessionStartedAt = Date.now()
                                start(spec.program, spec.args)
                                if (root.activeTab === 0 && visible) {
                                    forceActiveFocus()
                                }
                            }

                            Component.onCompleted: reconnect()
                            onReconnectRequested: reconnect()
                            onSessionExited: function(code) {
                                var elapsed = Date.now() - sessionStartedAt
                                var sshConnectFailed = activeMode === "ssh"
                                    && root.isRunning
                                    && vmName === (root.vm.name || "")
                                    && (code === 255 || (code !== 0 && (elapsed < 5000 || elapsed >= 58000)))
                                if (sshConnectFailed) {
                                    connectSerial("SSH unavailable — falling back to serial console…")
                                    return
                                }
                                writeStatusLine("\r\n\x1b[2m[Session exited with status " + code + " — press Enter to reconnect]\x1b[0m")
                            }

                            TapHandler {
                                acceptedButtons: Qt.RightButton
                                onTapped: function(point) { termMenu.popup(termView, point.position) }
                            }
                        }
                    }
                }

                ColumnLayout {
                    anchors.centerIn: parent
                    spacing: 16
                    visible: root.currentTermIdx < 0

                    Text {
                        Layout.alignment: Qt.AlignHCenter
                        text: (vm.name || "") + " is " + (vm.state || "stopped")
                        font.family: Theme.uiFont
                        font.pixelSize: 14
                        color: Theme.muted
                    }

                    OmButton {
                        Layout.alignment: Qt.AlignHCenter
                        visible: !root.isRunning
                        text: "Start Instance"
                        variant: "primary"
                        onClicked: App.startVm(vm.name)
                    }
                }
            }

            // TAB 1: Embedded Desktop (Gliff over SSH when available, QEMU VNC fallback otherwise)
            ColumnLayout {
                spacing: 0

                Item {
                    Layout.fillWidth: true
                    implicitHeight: 32

                    RowLayout {
                        anchors.fill: parent
                        anchors.leftMargin: 16
                        anchors.rightMargin: 10
                        spacing: 8

                        OmDot {
                            implicitWidth: 7
                            implicitHeight: 7
                            status: desktopView.backend === "gliff" || desktopView.backend === "vnc"
                                ? "running"
                                : (desktopView.backend === "connecting" ? "starting"
                                   : (desktopView.backend === "error" ? "error" : "stopped"))
                        }

                        Text {
                            text: desktopView.statusText.length > 0
                                ? desktopView.statusText
                                : (root.isRunning ? "Ready to connect" : ((vm.name || "") + " is " + (vm.state || "stopped")))
                            font.family: Theme.monoFont
                            font.pixelSize: 11
                            color: Theme.muted
                            elide: Text.ElideRight
                            Layout.fillWidth: true
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.backend === "vnc" && desktopView.gliffAvailable
                            text: "Try Gliff"
                            variant: "ghost"
                            muted: true
                            compact: true
                            onClicked: desktopView.switchBackend("gliff")
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.backend === "gliff" && desktopView.vncAvailable
                            text: "QEMU VNC"
                            variant: "ghost"
                            muted: true
                            compact: true
                            onClicked: desktopView.switchBackend("vnc")
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.backend === "vnc"
                            text: "Paste"
                            variant: "ghost"
                            muted: true
                            compact: true
                            tip: "Type host clipboard into VM (Ctrl+Shift+V)"
                            onClicked: {
                                desktopView.pasteClipboard()
                                desktopView.forceActiveFocus()
                            }
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning
                            text: "Reconnect"
                            variant: "ghost"
                            muted: true
                            compact: true
                            onClicked: desktopView.reconnect()
                        }

                        OmButton {
                            implicitHeight: 22
                            visible: root.isRunning && desktopView.gliffAvailable
                            text: "Pop Out"
                            variant: "ghost"
                            muted: true
                            compact: true
                            tip: "Open in standalone Gliff window"
                            onClicked: App.launchControl(vm.name, false)
                        }
                    }
                }

                Item {
                    Layout.fillWidth: true
                    Layout.fillHeight: true

                    DesktopView {
                        id: desktopView
                        anchors.fill: parent
                        backgroundColor: Theme.background
                        visible: root.isRunning
                    }

                    // Overlay while connecting, errored, or stopped
                    ColumnLayout {
                        anchors.centerIn: parent
                        spacing: 14
                        visible: !root.isRunning || (!desktopView.hasFrame && desktopView.backend !== "gliff" && desktopView.backend !== "vnc")

                        Text {
                            Layout.alignment: Qt.AlignHCenter
                            text: !root.isRunning
                                ? ((vm.name || "") + " is " + (vm.state || "stopped"))
                                : (desktopView.statusText.length > 0 ? desktopView.statusText : "Connecting to screen…")
                            font.family: Theme.uiFont
                            font.pixelSize: 14
                            color: desktopView.backend === "error" ? Theme.red : Theme.muted
                        }

                        RowLayout {
                            Layout.alignment: Qt.AlignHCenter
                            spacing: 8

                            OmButton {
                                visible: !root.isRunning
                                text: "Start Instance"
                                variant: "primary"
                                onClicked: App.startVm(vm.name)
                            }

                            OmButton {
                                visible: root.isRunning && desktopView.backend === "error"
                                text: "Retry"
                                variant: "primary"
                                onClicked: desktopView.reconnect()
                            }

                            OmButton {
                                visible: root.isRunning && desktopView.backend === "error" && desktopView.vncAvailable
                                text: "Use QEMU VNC"
                                onClicked: desktopView.switchBackend("vnc")
                            }
                        }
                    }
                }
            }

            // TAB 2: Snapshots (opened from ⋯ menu)
            OmPage {
                RowLayout {
                    Layout.fillWidth: true
                    spacing: 16

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 4

                        Text {
                            Layout.fillWidth: true
                            text: "Snapshots"
                            font.family: Theme.uiFont
                            font.pixelSize: 20
                            font.weight: Font.DemiBold
                            color: Theme.foreground
                        }

                        Text {
                            Layout.fillWidth: true
                            text: "Point-in-time checkpoints for " + (vm.name || "this instance") + " you can roll back to anytime."
                            font.family: Theme.uiFont
                            font.pixelSize: 13
                            color: Theme.muted
                            elide: Text.ElideRight
                        }
                    }

                    OmButton {
                        visible: (App.defaults.snapshot_keep || 0) > 0 && App.snapshots.length > (App.defaults.snapshot_keep || 0)
                        text: "Prune to " + App.defaults.snapshot_keep
                        variant: "ghost"
                        onClicked: App.pruneSnapshots(vm.name, App.defaults.snapshot_keep)
                    }

                    OmButton {
                        text: "Take Snapshot"
                        variant: "primary"
                        onClicked: takeSnapshotDialog.openForVm()
                    }
                }

                ColumnLayout {
                    Layout.fillWidth: true
                    Layout.topMargin: 32
                    visible: App.snapshots.length > 0
                    spacing: 0

                    OmSectionHeader { title: "Saved Checkpoints" }

                    Repeater {
                        model: App.snapshots
                        delegate: OmListRow {
                            required property var modelData

                            title: modelData.name || ""
                            monoTitle: true
                            tag: modelData.has_ram ? "Live" : "Disk"
                            tagTone: modelData.has_ram ? Theme.accent : Theme.muted
                            detail: {
                                var parts = []
                                if (modelData.created_at) parts.push(String(modelData.created_at).slice(0, 19).replace("T", " "))
                                if (modelData.vm_size) parts.push(modelData.vm_size)
                                return parts.join(" · ")
                            }

                            OmButton {
                                text: "Restore"
                                compact: true
                                onClicked: App.restoreSnapshot(vm.name, modelData.name)
                            }

                            OmButton {
                                text: "Delete"
                                variant: "ghost"
                                destructive: true
                                compact: true
                                onClicked: App.deleteSnapshot(vm.name, modelData.name)
                            }
                        }
                    }
                }

                ColumnLayout {
                    Layout.fillWidth: true
                    Layout.topMargin: 32
                    visible: App.snapshots.length === 0
                    spacing: 12

                    OmDivider { Layout.fillWidth: true }

                    Text {
                        Layout.fillWidth: true
                        Layout.topMargin: 36
                        text: "No snapshots yet"
                        horizontalAlignment: Text.AlignHCenter
                        font.family: Theme.uiFont
                        font.pixelSize: 14
                        color: Theme.foreground
                    }

                    Text {
                        Layout.fillWidth: true
                        text: "Capture a checkpoint before upgrades or risky experiments, then restore in seconds."
                        horizontalAlignment: Text.AlignHCenter
                        wrapMode: Text.WordWrap
                        font.family: Theme.uiFont
                        font.pixelSize: 13
                        color: Theme.muted
                    }

                    OmButton {
                        Layout.alignment: Qt.AlignHCenter
                        Layout.topMargin: 6
                        text: "Take Snapshot"
                        variant: "primary"
                        onClicked: takeSnapshotDialog.openForVm()
                    }
                }

                OmDialog {
                    id: takeSnapshotDialog

                    property string captureMode: "live" // "live" | "disk"

                    function openForVm() {
                        snapNameInput.text = ""
                        captureMode = (root.isRunning && vm.headless !== true) ? "live" : "disk"
                        open()
                        snapNameInput.forceActiveFocus()
                    }

                    width: 420
                    title: "Take Snapshot"
                    description: "Save a checkpoint of " + (vm.name || "this instance") + "."

                    onAccepted: {
                        var diskOnly = !root.isRunning || captureMode === "disk"
                        App.createSnapshot(vm.name, snapNameInput.text.trim(), diskOnly, App.defaults.snapshot_keep || 0)
                    }

                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: 16

                        OmField {
                            label: "Name"

                            OmTextField {
                                id: snapNameInput
                                Layout.fillWidth: true
                                placeholderText: "Timestamped automatically if blank"
                                onAccepted: takeSnapshotDialog.accept()
                            }
                        }

                        OmField {
                            visible: root.isRunning
                            label: "Capture"
                            hint: takeSnapshotDialog.captureMode === "live"
                                ? "Saves memory & disk — resumes right where you left off"
                                : "Quiesced disk only — smaller, boots fresh on restore"

                            OmSegmentedControl {
                                Layout.fillWidth: true
                                fill: true
                                model: [
                                    { value: "live", label: "Memory & disk" },
                                    { value: "disk", label: "Disk only" }
                                ]
                                value: takeSnapshotDialog.captureMode
                                onActivated: function(mode) { takeSnapshotDialog.captureMode = mode }
                            }
                        }
                    }

                    actions: [
                        OmButton {
                            text: "Cancel"
                            onClicked: takeSnapshotDialog.reject()
                        },
                        OmButton {
                            text: "Take Snapshot"
                            variant: "primary"
                            onClicked: takeSnapshotDialog.accept()
                        }
                    ]
                }
            }

            // TAB 3: Overview (opened from ⋯ menu)
            OmPage {
                OmSectionHeader { title: "Instance" }

                GridLayout {
                    Layout.fillWidth: true
                    columns: 2
                    columnSpacing: 40
                    rowSpacing: 0
                    uniformCellWidths: true

                    KeyValue { label: "Image"; value: vm.image || vm.iso || "Blank disk" }
                    KeyValue { label: "Mode"; value: vm.mode || "tiny" }
                    KeyValue { label: "Compute"; value: (vm.vcpus || 0) + " vCPU · " + (vm.memory_mb || 0) + " MB" }
                    KeyValue {
                        label: "Disk"
                        value: (vm.disk_gb || 0) + " GB" + (vm.disk_actual_bytes ? (" (" + App.formatBytes(vm.disk_actual_bytes) + " used)") : "")
                    }
                    KeyValue { label: "Firmware"; value: vm.uefi ? "UEFI (OVMF)" : "BIOS" }
                    KeyValue { label: "Username"; value: vm.username || "omarchy" }
                    KeyValue { label: "Network"; value: (vm.network_mode || "user") + (vm.ssh_port ? (" · port " + vm.ssh_port) : "") }
                    KeyValue {
                        label: "Isolation"
                        value: {
                            var flags = []
                            if (vm.isolate_network === true) flags.push("isolated network")
                            if (vm.pure_tailscale_ssh === true) flags.push("pure Tailscale SSH")
                            if (vm.tailscale_accept_routes === false) flags.push("no accept routes")
                            return flags.length > 0 ? flags.join(" · ") : "—"
                        }
                    }
                    KeyValue { label: "Tailscale DNS"; value: vm.tailscale_dns || "—" }
                    KeyValue { label: "Tailscale IP"; value: vm.tailscale_ip || "—" }
                }

                OmSectionHeader {
                    Layout.topMargin: 36
                    title: "Access"
                }

                CommandRow {
                    label: "SSH"
                    command: App.sshCommandForVm(vm)
                }

                CommandRow {
                    label: "Remote desktop"
                    command: App.gliffCommandForVm(vm)
                }

                OmSectionHeader {
                    Layout.topMargin: 36
                    visible: cloudInit.visible
                    title: "Cloud-init"
                }

                Rectangle {
                    id: cloudInit
                    Layout.fillWidth: true
                    Layout.topMargin: 12
                    visible: Boolean(vm.cloud_init && vm.cloud_init.length > 0)
                    implicitHeight: cloudInitText.implicitHeight + 24
                    radius: 8
                    color: Qt.alpha(Theme.foreground, 0.04)

                    Text {
                        id: cloudInitText
                        anchors.fill: parent
                        anchors.margins: 12
                        text: vm.cloud_init || ""
                        font.family: Theme.monoFont
                        font.pixelSize: 12
                        color: Theme.foreground
                        wrapMode: Text.WrapAnywhere
                    }
                }
            }
        }

        AgentChatDrawer {
            id: agentDrawer
            visible: root.agentDrawerOpen
            Layout.preferredWidth: 360
            Layout.fillHeight: true
            vmName: root.vm ? (root.vm.name || "") : ""
            onCloseRequested: root.agentDrawerOpen = false
        }
        }
    }
}
