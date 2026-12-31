import QtQuick
import QtQuick.Layouts

Rectangle {
    id: sidebar

    property string currentSection: "vm" // "vm" | "templates" | "settings"
    signal openNewVm()
    signal openAddHost()
    signal sectionSelected(string section)

    color: Theme.surface

    function vmAddressHint(vm) {
        if (vm.tailscale_dns && vm.tailscale_dns.length > 0) return vm.tailscale_dns
        if (vm.tailscale_ip && vm.tailscale_ip.length > 0) return vm.tailscale_ip
        if (vm.network_mode === "bridge" && vm.guest_ips && vm.guest_ips.length > 0) return vm.guest_ips[0]
        var state = vm.state || ""
        if (state === "running" || state === "starting") return ""
        return state
    }

    // "32C · 40/60 GB · 746 GB free"
    function hostTelemetry() {
        if (!App.connected) {
            return App.connectionError.length > 0 ? App.connectionError : "Disconnected"
        }
        var info = App.hostInfo
        var parts = []
        if (info.cpu_cores) parts.push(info.cpu_cores + "C")
        if (info.mem_total_bytes) {
            var total = App.formatBytes(info.mem_total_bytes)
            var used = App.formatBytes(info.mem_used_bytes || 0)
            var unit = total.slice(total.lastIndexOf(" "))
            parts.push((used.endsWith(unit) ? used.slice(0, -unit.length) : used) + "/" + total)
        }
        if (info.disk_free_bytes) parts.push(App.formatBytes(info.disk_free_bytes) + " free")
        return parts.length > 0 ? parts.join(" · ") : "Connected"
    }

    component NavRow: Rectangle {
        id: nav

        property string label: ""
        property string count: ""
        property bool current: false
        signal clicked()

        Layout.fillWidth: true
        implicitHeight: 30
        radius: 6
        color: current ? Qt.alpha(Theme.accent, 0.13)
                       : Qt.alpha(Theme.foreground, navMouse.containsMouse ? 0.05 : 0)

        Behavior on color { ColorAnimation { duration: 100 } }

        MouseArea {
            id: navMouse
            anchors.fill: parent
            hoverEnabled: true
            cursorShape: Qt.PointingHandCursor
            onClicked: nav.clicked()
        }

        Text {
            anchors.verticalCenter: parent.verticalCenter
            anchors.left: parent.left
            anchors.leftMargin: 10
            text: nav.label
            font.family: Theme.uiFont
            font.pixelSize: 13
            font.weight: nav.current ? Font.Medium : Font.Normal
            color: nav.current || navMouse.containsMouse ? Theme.foreground : Qt.alpha(Theme.foreground, 0.75)
        }

        Text {
            anchors.verticalCenter: parent.verticalCenter
            anchors.right: parent.right
            anchors.rightMargin: 10
            text: nav.count
            font.family: Theme.monoFont
            font.pixelSize: 11
            color: Theme.muted
        }
    }

    ColumnLayout {
        anchors.fill: parent
        anchors.rightMargin: 1
        spacing: 0

        // Host row: its hairline continues the main header's across the window
        RowLayout {
            Layout.fillWidth: true
            Layout.preferredHeight: 47
            Layout.leftMargin: 14
            Layout.rightMargin: 8
            spacing: 2

            OmDot {
                implicitWidth: 8
                implicitHeight: 8
                tone: App.connected ? Theme.green : (App.loading ? Theme.yellow : Theme.red)
            }

            Text {
                visible: App.hosts.length <= 1
                Layout.fillWidth: true
                Layout.leftMargin: 6
                text: App.activeHost.name || "Local"
                font.family: Theme.uiFont
                font.pixelSize: 13
                font.weight: Font.DemiBold
                color: Theme.foreground
                elide: Text.ElideRight
            }

            OmComboBox {
                id: hostCombo
                visible: App.hosts.length > 1
                Layout.fillWidth: true
                flat: true
                model: App.hosts
                textRole: "name"
                detailFor: function(host) { return host.isLocal ? "local" : "remote" }
                currentIndex: {
                    for (var i = 0; i < App.hosts.length; ++i) {
                        if (App.hosts[i].id === App.activeHostId) return i
                    }
                    return 0
                }
                onActivated: function(idx) {
                    if (idx >= 0 && idx < App.hosts.length) {
                        App.selectHost(App.hosts[idx].id)
                    }
                }
            }

            OmButton {
                glyph: "plus"
                variant: "ghost"
                muted: true
                compact: true
                tip: "Add remote hypervisor"
                onClicked: sidebar.openAddHost()
            }
        }

        OmDivider { Layout.fillWidth: true }

        // Telemetry whisper, level with the terminal session strip
        Text {
            Layout.fillWidth: true
            Layout.preferredHeight: 32
            Layout.leftMargin: 18
            Layout.rightMargin: 12
            text: sidebar.hostTelemetry()
            verticalAlignment: Text.AlignVCenter
            font.family: Theme.monoFont
            font.pixelSize: 11
            color: (App.connected || App.loading) ? Theme.muted : Theme.red
            elide: Text.ElideRight
        }

        // Instances
        RowLayout {
            Layout.fillWidth: true
            Layout.leftMargin: 18
            Layout.rightMargin: 8
            Layout.topMargin: 8
            Layout.bottomMargin: 4
            spacing: 6

            Text {
                text: "INSTANCES"
                font.family: Theme.uiFont
                font.pixelSize: 11
                font.weight: Font.DemiBold
                font.letterSpacing: 0.6
                color: Theme.muted
            }

            Text {
                Layout.fillWidth: true
                visible: App.vms.length > 0
                text: App.vms.length
                font.family: Theme.monoFont
                font.pixelSize: 11
                color: Qt.alpha(Theme.foreground, 0.3)
            }

            Item {
                Layout.fillWidth: true
                visible: App.vms.length === 0
            }

            OmButton {
                text: "New"
                glyph: "plus"
                variant: "ghost"
                muted: true
                compact: true
                spacing: 3
                enabled: App.connected
                tip: "New virtual machine"
                onClicked: sidebar.openNewVm()
            }
        }

        Item {
            Layout.fillWidth: true
            Layout.fillHeight: true

            ListView {
                id: vmList
                anchors.fill: parent
                anchors.leftMargin: 8
                anchors.rightMargin: 8
                clip: true
                spacing: 2
                model: App.vms

                delegate: Rectangle {
                    required property var modelData
                    readonly property bool isSelected: sidebar.currentSection === "vm" && App.selectedVmName === modelData.name
                    readonly property string addressHint: sidebar.vmAddressHint(modelData)

                    width: vmList.width
                    height: addressHint.length > 0 ? 46 : 36
                    radius: 6
                    color: isSelected ? Qt.alpha(Theme.accent, 0.13)
                                      : Qt.alpha(Theme.foreground, vmRowMouse.containsMouse ? 0.05 : 0)

                    Behavior on color { ColorAnimation { duration: 100 } }

                    MouseArea {
                        id: vmRowMouse
                        anchors.fill: parent
                        hoverEnabled: true
                        cursorShape: Qt.PointingHandCursor
                        onClicked: {
                            App.selectVm(modelData.name)
                            sidebar.sectionSelected("vm")
                        }
                    }

                    RowLayout {
                        anchors.fill: parent
                        anchors.leftMargin: 11
                        anchors.rightMargin: 10
                        spacing: 10

                        OmDot { status: modelData.state || "stopped" }

                        ColumnLayout {
                            Layout.fillWidth: true
                            spacing: 2

                            RowLayout {
                                Layout.fillWidth: true
                                spacing: 6

                                Text {
                                    Layout.fillWidth: true
                                    text: modelData.name
                                    font.family: Theme.uiFont
                                    font.pixelSize: 13
                                    font.weight: Font.Medium
                                    color: Theme.foreground
                                    elide: Text.ElideRight
                                }

                                Text {
                                    text: (modelData.preset || modelData.mode || "").toLowerCase()
                                    font.family: Theme.monoFont
                                    font.pixelSize: 10
                                    color: Theme.muted
                                }
                            }

                            Text {
                                Layout.fillWidth: true
                                visible: addressHint.length > 0
                                text: addressHint
                                font.family: Theme.monoFont
                                font.pixelSize: 11
                                color: Theme.muted
                                elide: Text.ElideRight
                            }
                        }
                    }
                }
            }

            Text {
                anchors.centerIn: parent
                width: parent.width - 40
                visible: App.vms.length === 0
                text: App.connected ? "No instances yet" : "Not connected to a host"
                horizontalAlignment: Text.AlignHCenter
                wrapMode: Text.WordWrap
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
            }
        }

        OmDivider { Layout.fillWidth: true }

        // Navigation
        ColumnLayout {
            Layout.fillWidth: true
            Layout.margins: 8
            spacing: 2

            NavRow {
                label: "Templates"
                count: App.images.length > 0 ? App.images.length : ""
                current: sidebar.currentSection === "templates"
                onClicked: sidebar.sectionSelected("templates")
            }

            NavRow {
                label: "Settings"
                current: sidebar.currentSection === "settings"
                onClicked: sidebar.sectionSelected("settings")
            }
        }
    }

    Rectangle {
        anchors.top: parent.top
        anchors.bottom: parent.bottom
        anchors.right: parent.right
        width: 1
        color: Theme.border
    }
}
