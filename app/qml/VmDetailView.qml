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

            // TAB 1: Embedded Desktop (streaming remote display with automatic fallback)
            Item {
                id: screenTab

                readonly property bool isError: root.isRunning && desktopView.backend === "error"
                readonly property bool isConnecting: root.isRunning && !isError && !desktopView.hasFrame
                readonly property bool showOverlay: !root.isRunning || isError || isConnecting

                DesktopView {
                    id: desktopView
                    anchors.fill: parent
                    backgroundColor: Theme.background
                    visible: root.isRunning
                }

                // Overlay while connecting, errored, or stopped (fades out cleanly on first frame)
                Item {
                    id: screenOverlay
                    anchors.fill: parent
                    opacity: screenTab.showOverlay ? 1.0 : 0.0
                    visible: opacity > 0.0

                    Behavior on opacity {
                        NumberAnimation { duration: 180; easing.type: Easing.OutQuad }
                    }

                    Rectangle {
                        anchors.fill: parent
                        color: Theme.background
                    }

                    ColumnLayout {
                        anchors.centerIn: parent
                        spacing: 18

                        // CRT power-on monitor glyph
                        Rectangle {
                            id: crtTube
                            Layout.alignment: Qt.AlignHCenter
                            width: 120
                            height: 76
                            radius: 8
                            color: "transparent"
                            border.width: 1
                            border.color: screenTab.isError ? Qt.alpha(Theme.red, 0.55) : Theme.border

                            Rectangle {
                                id: crtBeam
                                anchors.centerIn: parent
                                visible: root.isRunning
                                width: screenTab.isError ? 88 : 4
                                height: 2
                                radius: 1
                                color: screenTab.isError ? Theme.red : Theme.accent
                                opacity: screenTab.isError ? 0.85 : 1.0
                            }

                            SequentialAnimation {
                                id: crtLoop
                                running: screenTab.isConnecting && screenOverlay.visible
                                loops: Animation.Infinite
                                onRunningChanged: {
                                    if (!running) {
                                        crtBeam.width = screenTab.isError ? 88 : 4
                                        crtBeam.height = 2
                                        crtBeam.opacity = screenTab.isError ? 0.85 : 1.0
                                    }
                                }
                                NumberAnimation { target: crtBeam; property: "width"; from: 4; to: 88; duration: 420; easing.type: Easing.OutCubic }
                                ParallelAnimation {
                                    NumberAnimation { target: crtBeam; property: "height"; from: 2; to: 44; duration: 520; easing.type: Easing.OutQuad }
                                    NumberAnimation { target: crtBeam; property: "opacity"; from: 1.0; to: 0.14; duration: 520 }
                                }
                                PauseAnimation { duration: 600 }
                                ParallelAnimation {
                                    NumberAnimation { target: crtBeam; property: "height"; to: 2; duration: 180; easing.type: Easing.InQuad }
                                    NumberAnimation { target: crtBeam; property: "opacity"; to: 1.0; duration: 180 }
                                }
                                NumberAnimation { target: crtBeam; property: "width"; to: 4; duration: 260; easing.type: Easing.InCubic }
                                PauseAnimation { duration: 500 }
                            }
                        }

                        ColumnLayout {
                            Layout.alignment: Qt.AlignHCenter
                            spacing: 6

                            Text {
                                id: screenCaption
                                property int dotCount: 0
                                Layout.alignment: Qt.AlignHCenter
                                text: !root.isRunning
                                    ? ((vm.name || "") + " is " + (vm.state || "stopped"))
                                    : (screenTab.isError
                                       ? "Couldn't reach the screen"
                                       : ("Connecting to screen" + ".".repeat(dotCount) + " ".repeat(3 - dotCount)))
                                font.family: screenTab.isConnecting ? Theme.monoFont : Theme.uiFont
                                font.pixelSize: screenTab.isConnecting ? 12 : 14
                                color: screenTab.isError ? Theme.red : Theme.muted

                                Timer {
                                    interval: 400
                                    repeat: true
                                    running: screenTab.isConnecting && screenOverlay.visible
                                    onTriggered: screenCaption.dotCount = (screenCaption.dotCount + 1) % 4
                                }
                            }

                            Text {
                                Layout.alignment: Qt.AlignHCenter
                                Layout.maximumWidth: 360
                                visible: screenTab.isError && desktopView.statusText.length > 0
                                text: desktopView.statusText
                                horizontalAlignment: Text.AlignHCenter
                                wrapMode: Text.WordWrap
                                font.family: Theme.monoFont
                                font.pixelSize: 11
                                color: Theme.muted
                            }
                        }

                        RowLayout {
                            Layout.alignment: Qt.AlignHCenter
                            visible: !root.isRunning || screenTab.isError
                            spacing: 8

                            OmButton {
                                visible: !root.isRunning
                                text: "Start Instance"
                                variant: "primary"
                                onClicked: App.startVm(vm.name)
                            }

                            OmButton {
                                visible: screenTab.isError
                                text: "Retry"
                                variant: "primary"
                                onClicked: desktopView.reconnect()
                            }

                            OmButton {
                                visible: screenTab.isError && desktopView.vncAvailable
                                text: "Use fallback display"
                                onClicked: desktopView.switchBackend("vnc")
                            }
                        }
                    }
                }
            }

            // TAB 2: Snapshots (opened from ⋯ menu)
            OmPage {
                id: snapshotsPage

                property string chosenMode: ""
                readonly property string captureMode: !root.isRunning
                    ? "disk"
                    : (chosenMode.length > 0 ? chosenMode : (vm.headless === true ? "disk" : "live"))

                function submitSnapshot() {
                    if (!vm || !vm.name) return
                    var diskOnly = !root.isRunning || captureMode === "disk"
                    App.createSnapshot(vm.name, snapNameInput.text.trim(), diskOnly, App.defaults.snapshot_keep || 0)
                    snapNameInput.text = ""
                }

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
                        text: "Checkpoints of " + (vm.name || "this instance") + ". Restore one to roll back."
                        font.family: Theme.uiFont
                        font.pixelSize: 13
                        color: Theme.muted
                        elide: Text.ElideRight
                    }
                }

                // Inline capture row
                RowLayout {
                    Layout.fillWidth: true
                    Layout.topMargin: 28
                    spacing: 8

                    OmTextField {
                        id: snapNameInput
                        Layout.fillWidth: true
                        placeholderText: "Name — timestamped if blank"
                        onAccepted: snapshotsPage.submitSnapshot()
                    }

                    OmSegmentedControl {
                        visible: root.isRunning
                        model: [
                            { value: "live", label: "Memory & disk" },
                            { value: "disk", label: "Disk only" }
                        ]
                        value: snapshotsPage.captureMode
                        onActivated: function(mode) { snapshotsPage.chosenMode = mode }
                    }

                    OmButton {
                        text: "Snapshot"
                        variant: "primary"
                        onClicked: snapshotsPage.submitSnapshot()
                    }
                }

                Text {
                    Layout.fillWidth: true
                    Layout.topMargin: 8
                    text: !root.isRunning
                        ? "Instance is stopped, so this captures disk only."
                        : (snapshotsPage.captureMode === "live"
                           ? "Saves memory and disk. Resumes right where you left off."
                           : "Disk only. Smaller, boots fresh on restore.")
                    font.family: Theme.uiFont
                    font.pixelSize: 11
                    color: Theme.muted
                }

                // Snapshot list (or hairline empty row in the same slot)
                ColumnLayout {
                    Layout.fillWidth: true
                    Layout.topMargin: 20
                    spacing: 0

                    OmDivider { Layout.fillWidth: true }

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

                    Item {
                        Layout.fillWidth: true
                        implicitHeight: 58
                        visible: App.snapshots.length === 0

                        Text {
                            anchors.verticalCenter: parent.verticalCenter
                            anchors.left: parent.left
                            anchors.right: parent.right
                            text: "No snapshots yet. Take one before an upgrade or a risky experiment."
                            font.family: Theme.monoFont
                            font.pixelSize: 11
                            color: Theme.muted
                            elide: Text.ElideRight
                        }

                        OmDivider {
                            anchors.left: parent.left
                            anchors.right: parent.right
                            anchors.bottom: parent.bottom
                        }
                    }
                }

                RowLayout {
                    Layout.fillWidth: true
                    Layout.topMargin: 12
                    visible: (App.defaults.snapshot_keep || 0) > 0 && App.snapshots.length > (App.defaults.snapshot_keep || 0)
                    spacing: 12

                    Text {
                        Layout.fillWidth: true
                        text: App.snapshots.length + " snapshots · keeping " + App.defaults.snapshot_keep
                        font.family: Theme.monoFont
                        font.pixelSize: 11
                        color: Theme.muted
                    }

                    OmButton {
                        text: "Prune to " + App.defaults.snapshot_keep
                        variant: "ghost"
                        compact: true
                        onClicked: App.pruneSnapshots(vm.name, App.defaults.snapshot_keep)
                    }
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
                    KeyValue { label: "Username"; value: vm.username || "omarchy" }
                    KeyValue { label: "Network"; value: vm.network_mode === "bridge" ? "Bridge" : "Local" }
                    KeyValue {
                        label: "Isolation"
                        value: {
                            var flags = []
                            if (vm.isolate_network === true) flags.push("isolated network")
                            if (vm.pure_tailscale_ssh === true) flags.push("pure Tailscale SSH")
                            if (vm.tailscale_accept_routes === false) flags.push("no accept routes")
                            return flags.join(" · ")
                        }
                        visible: value.length > 0
                    }
                    KeyValue {
                        label: "Tailscale DNS"
                        value: vm.tailscale_dns || ""
                        visible: value.length > 0
                    }
                    KeyValue {
                        label: "Tailscale IP"
                        value: vm.tailscale_ip || ""
                        visible: value.length > 0
                    }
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
