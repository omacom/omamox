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
        return ""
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
        if (connectedDesktopVm.length > 0 && (!isRunning || !vm || vm.name !== connectedDesktopVm)) {
            connectedDesktopVm = ""
            desktopView.stop()
        }
        if (activeTab === 1 && vm && vm.name && isRunning) {
            if (forceReconnect || connectedDesktopVm !== vm.name || desktopView.backend === "idle") {
                connectedDesktopVm = vm.name
                desktopView.start(App.desktopSpec(vm.name))
            }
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
        if (!vm || !vm.name) return false
        if (App.startupTab === "screen") {
            activeTab = 1
            App.consumeStartupTab()
            return true
        } else if (App.startupTab === "terminal") {
            activeTab = 0
            App.consumeStartupTab()
            return true
        }
        return false
    }

    function syncAgentVm() {
        AgentChat.setActiveVm(vm || ({}), App.activeHost || ({}))
    }

    Component.onCompleted: {
        syncAgentVm()
        if (!applyStartupTab() && vm && vm.name) {
            activeTab = (vm.mode === "full") ? 1 : 0
        }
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
            if (!applyStartupTab() && name.length > 0 && !sameVm) {
                activeTab = (vm.mode === "full") ? 1 : 0
            }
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
            } else if (name.length > 0 && !isRunning && currentTermIdx >= 0) {
                closeTerminalForVm(name)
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
                        var ip = root.vmDisplayIp()
                        if (ip.length > 0) parts.push(ip)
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
                id: terminalTab

                readonly property var activeTerm: root.currentTermIdx >= 0 ? termRepeater.itemAt(root.currentTermIdx) : null
                readonly property bool isConnecting: root.isRunning && (!activeTerm || !activeTerm.hasOutput)
                readonly property bool showOverlay: !root.isRunning || isConnecting

                Item {
                    anchors.fill: parent
                    anchors.leftMargin: 10
                    anchors.topMargin: 6
                    visible: root.isRunning && root.currentTermIdx >= 0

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

                // Unified connecting / stopped / paused overlay (same effect as Screen)
                Item {
                    id: terminalOverlay
                    anchors.fill: parent
                    opacity: terminalTab.showOverlay ? 1.0 : 0.0
                    visible: opacity > 0.0
                    enabled: terminalTab.showOverlay

                    Behavior on opacity {
                        NumberAnimation { duration: 180; easing.type: Easing.OutQuad }
                    }

                    Rectangle {
                        anchors.fill: parent
                        color: Theme.background
                    }

                    OmBootSplash {
                        id: terminalSplash
                        anchors.horizontalCenter: parent.horizontalCenter
                        anchors.verticalCenter: parent.verticalCenter
                        anchors.verticalCenterOffset: -36
                        mode: terminalTab.isConnecting
                            ? "connecting"
                            : (root.isPaused ? "paused" : "standby")
                        maxWidth: Math.max(324, terminalOverlay.width - 96)
                    }

                    ColumnLayout {
                        anchors.top: terminalSplash.bottom
                        anchors.topMargin: 20
                        anchors.horizontalCenter: parent.horizontalCenter
                        spacing: 18

                        Text {
                            Layout.alignment: Qt.AlignHCenter
                            visible: terminalTab.isConnecting
                            text: "Connecting to " + (vm.name || "terminal")
                            font.family: Theme.monoFont
                            font.pixelSize: 13
                            color: Theme.foreground
                        }

                        RowLayout {
                            Layout.alignment: Qt.AlignHCenter
                            visible: !root.isRunning
                            spacing: 6

                            Text {
                                text: vm.name || ""
                                font.family: Theme.uiFont
                                font.pixelSize: 14
                                font.weight: Font.DemiBold
                                color: Theme.foreground
                            }

                            Text {
                                text: root.isPaused ? "is paused" : "is stopped"
                                font.family: Theme.uiFont
                                font.pixelSize: 14
                                color: Theme.muted
                            }
                        }

                        OmButton {
                            Layout.alignment: Qt.AlignHCenter
                            visible: !root.isRunning
                            enabled: !App.busy
                            text: root.isPaused ? "Resume" : "Start"
                            variant: "primary"
                            onClicked: root.isPaused ? App.resumeVm(vm.name) : App.startVm(vm.name)
                        }
                    }
                }
            }

            // TAB 1: Embedded Desktop (streaming remote display with automatic fallback)
            Item {
                id: screenTab

                readonly property bool isError: root.isRunning && desktopView.backend === "error"
                readonly property bool isConnecting: root.isRunning && !isError && !desktopView.hasFrame
                readonly property bool showOverlay: !root.isRunning || isError || isConnecting
                property string shortcutHintText: ""
                property bool shortcutHintActive: false
                property bool shownCaptureHintOnce: false

                function showShortcutHint(text, active) {
                    shortcutHintText = text
                    shortcutHintActive = active
                    shortcutHintTimer.restart()
                }

                function clearShortcutHint() {
                    shortcutHintTimer.stop()
                    shortcutHintText = ""
                }

                onShowOverlayChanged: {
                    if (showOverlay) {
                        clearShortcutHint()
                    }
                }

                Timer {
                    id: shortcutHintTimer
                    interval: 2800
                    onTriggered: screenTab.shortcutHintText = ""
                }

                DesktopView {
                    id: desktopView
                    objectName: "desktopView"
                    anchors.fill: parent
                    backgroundColor: Theme.background
                    visible: root.isRunning
                    onShortcutsCapturedChanged: {
                        if (shortcutsCaptured) {
                            if (!screenTab.shownCaptureHintOnce) {
                                screenTab.shownCaptureHintOnce = true
                                screenTab.showShortcutHint("Super captured · Shift+Esc to release", true)
                            } else if (screenTab.shortcutHintText.length > 0 && !screenTab.shortcutHintActive) {
                                screenTab.clearShortcutHint()
                            }
                        }
                    }
                    onShortcutsReleased: {
                        screenTab.showShortcutHint("Shortcuts released · Click screen to capture", false)
                    }
                }

                OmSurface {
                    id: shortcutHintPill
                    anchors.horizontalCenter: parent.horizontalCenter
                    anchors.bottom: parent.bottom
                    anchors.bottomMargin: 16
                    z: 2
                    implicitWidth: shortcutHintRow.implicitWidth + 24
                    implicitHeight: 32
                    opacity: (!screenTab.showOverlay && screenTab.shortcutHintText.length > 0) ? 0.94 : 0.0
                    visible: opacity > 0.0

                    Behavior on opacity {
                        NumberAnimation { duration: 180; easing.type: Easing.OutQuad }
                    }

                    RowLayout {
                        id: shortcutHintRow
                        anchors.centerIn: parent
                        spacing: 8

                        OmDot {
                            tone: screenTab.shortcutHintActive ? Theme.accent : Theme.muted
                        }

                        Text {
                            text: screenTab.shortcutHintText
                            font.family: Theme.uiFont
                            font.pixelSize: 12
                            color: Theme.foreground
                        }
                    }
                }

                // Overlay while connecting, errored, or stopped (fades out cleanly on first frame)
                Item {
                    id: screenOverlay
                    anchors.fill: parent
                    opacity: screenTab.showOverlay ? 1.0 : 0.0
                    visible: opacity > 0.0
                    enabled: screenTab.showOverlay

                    Behavior on opacity {
                        NumberAnimation { duration: 180; easing.type: Easing.OutQuad }
                    }

                    Rectangle {
                        anchors.fill: parent
                        color: Theme.background
                    }

                    OmBootSplash {
                        id: screenSplash
                        anchors.horizontalCenter: parent.horizontalCenter
                        anchors.verticalCenter: parent.verticalCenter
                        anchors.verticalCenterOffset: -36
                        mode: screenTab.isError
                            ? "error"
                            : (screenTab.isConnecting
                                ? "connecting"
                                : (root.isPaused ? "paused" : "standby"))
                        maxWidth: Math.max(324, screenOverlay.width - 96)
                    }

                    ColumnLayout {
                        anchors.top: screenSplash.bottom
                        anchors.topMargin: 20
                        anchors.horizontalCenter: parent.horizontalCenter
                        spacing: 18

                        Text {
                            Layout.alignment: Qt.AlignHCenter
                            visible: screenTab.isConnecting
                            text: "Connecting to " + (vm.name || "screen")
                            font.family: Theme.monoFont
                            font.pixelSize: 13
                            color: Theme.foreground
                        }

                        ColumnLayout {
                            Layout.alignment: Qt.AlignHCenter
                            visible: !root.isRunning || screenTab.isError
                            spacing: 6

                            RowLayout {
                                Layout.alignment: Qt.AlignHCenter
                                visible: !root.isRunning
                                spacing: 6

                                Text {
                                    text: vm.name || ""
                                    font.family: Theme.uiFont
                                    font.pixelSize: 14
                                    font.weight: Font.DemiBold
                                    color: Theme.foreground
                                }

                                Text {
                                    text: root.isPaused ? "is paused" : "is stopped"
                                    font.family: Theme.uiFont
                                    font.pixelSize: 14
                                    color: Theme.muted
                                }
                            }

                            Text {
                                Layout.alignment: Qt.AlignHCenter
                                visible: screenTab.isError
                                text: "Couldn't reach the screen"
                                font.family: Theme.uiFont
                                font.pixelSize: 14
                                color: Theme.red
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
                                enabled: !App.busy
                                text: root.isPaused ? "Resume" : "Start"
                                variant: "primary"
                                onClicked: root.isPaused ? App.resumeVm(vm.name) : App.startVm(vm.name)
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
                    App.createSnapshot(vm.name, snapNameInput.text.trim(), diskOnly, 0)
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
