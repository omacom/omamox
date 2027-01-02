import QtQuick
import QtQuick.Layouts

Rectangle {
    id: sidebar

    property string currentSection: "vm" // "vm" | "settings"
    signal openNewVm()
    signal sectionSelected(string section)

    color: Theme.surface

    component NavRow: Rectangle {
        id: nav

        property string label: ""
        property bool current: false
        signal clicked()

        Layout.fillWidth: true
        implicitHeight: 32
        radius: 6
        color: current
            ? (Theme.isLight ? Theme.background : Qt.alpha(Theme.foreground, 0.095))
            : Qt.alpha(Theme.foreground, navMouse.containsMouse ? 0.045 : 0)
        border.width: current ? 1 : 0
        border.color: Theme.border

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
            color: nav.current || navMouse.containsMouse ? Theme.foreground : Qt.alpha(Theme.foreground, 0.72)
        }
    }

    ColumnLayout {
        anchors.fill: parent
        anchors.rightMargin: 1
        spacing: 0

        // Top header: aligns hairline at y = 47 with VmDetailView's 48px header.
        // Single host shows "Instances" directly; multiple hosts show the host switcher.
        RowLayout {
            Layout.fillWidth: true
            Layout.preferredHeight: 47
            Layout.leftMargin: App.hosts.length > 1 ? 12 : 18
            Layout.rightMargin: 8
            spacing: 4

            // Single-host title + quiet count
            Text {
                visible: App.hosts.length <= 1
                text: "Instances"
                font.family: Theme.uiFont
                font.pixelSize: 13
                font.weight: Font.DemiBold
                color: Theme.foreground
            }

            Text {
                visible: App.hosts.length <= 1 && App.vms.length > 0
                Layout.leftMargin: 2
                text: App.vms.length
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Qt.alpha(Theme.foreground, 0.38)
            }

            Item {
                visible: App.hosts.length <= 1
                Layout.fillWidth: true
            }

            // Multi-host switcher
            OmDot {
                visible: App.hosts.length > 1
                implicitWidth: 7
                implicitHeight: 7
                Layout.leftMargin: 2
                tone: App.connected ? Theme.green : (App.loading ? Theme.yellow : Theme.red)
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
                text: "New"
                glyph: "plus"
                variant: "ghost"
                muted: true
                compact: true
                spacing: 3
                enabled: App.connected
                tip: "New instance"
                onClicked: sidebar.openNewVm()
            }
        }

        OmDivider { Layout.fillWidth: true }

        // Conditional offline banner (0px when connected or loading)
        Rectangle {
            visible: !App.connected && !App.loading
            Layout.fillWidth: true
            Layout.leftMargin: 8
            Layout.rightMargin: 8
            Layout.topMargin: 8
            implicitHeight: 32
            radius: 6
            color: Qt.alpha(Theme.red, 0.10)
            border.width: 1
            border.color: Qt.alpha(Theme.red, 0.22)

            RowLayout {
                anchors.fill: parent
                anchors.leftMargin: 10
                anchors.rightMargin: 4
                spacing: 8

                OmDot {
                    implicitWidth: 6
                    implicitHeight: 6
                    tone: Theme.red
                }

                Text {
                    Layout.fillWidth: true
                    text: App.connectionError.length > 0 ? App.connectionError : "Hypervisor offline"
                    font.family: Theme.uiFont
                    font.pixelSize: 11
                    font.weight: Font.Medium
                    color: Theme.red
                    elide: Text.ElideRight
                }

                OmButton {
                    glyph: "refresh"
                    variant: "ghost"
                    compact: true
                    muted: true
                    tip: "Retry connection"
                    onClicked: App.refreshAll()
                }
            }
        }

        // Instances list
        Item {
            Layout.fillWidth: true
            Layout.fillHeight: true

            ListView {
                id: vmList
                anchors.fill: parent
                anchors.leftMargin: 8
                anchors.rightMargin: 8
                topMargin: 8
                bottomMargin: 8
                clip: true
                spacing: 2
                model: App.vms

                delegate: Rectangle {
                    id: vmRow

                    required property var modelData
                    readonly property bool isSelected: sidebar.currentSection === "vm" && App.selectedVmName === modelData.name
                    readonly property string vmState: modelData.state || "stopped"
                    readonly property bool isStopped: vmState === "stopped"
                    readonly property bool isTransitional: vmState === "starting" || vmState === "stopping"
                    readonly property string trailText: {
                        if (vmState === "starting") return "starting"
                        if (vmState === "stopping") return "stopping"
                        if (vmState === "paused") return "paused"
                        if (vmState === "error") return "error"
                        if (modelData.ephemeral === true) return "scratch"
                        return ""
                    }

                    width: vmList.width
                    height: 34
                    radius: 6
                    color: isSelected
                        ? (Theme.isLight ? Theme.background : Qt.alpha(Theme.foreground, 0.095))
                        : (vmRowMouse.containsMouse ? Qt.alpha(Theme.foreground, 0.045) : "transparent")
                    border.width: isSelected ? 1 : 0
                    border.color: Theme.border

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
                        anchors.leftMargin: 10
                        anchors.rightMargin: 10
                        spacing: 9

                        OmDot {
                            status: vmRow.vmState
                            implicitWidth: 7
                            implicitHeight: 7
                            antialiasing: true
                            color: vmRow.isStopped ? "transparent" : tone
                            border.width: vmRow.isStopped ? 1.5 : 0
                            border.color: Qt.alpha(Theme.foreground, vmRow.isSelected ? 0.42 : 0.28)
                            opacity: 1.0

                            SequentialAnimation on opacity {
                                running: vmRow.isTransitional
                                loops: Animation.Infinite
                                NumberAnimation { from: 1.0; to: 0.3; duration: 650; easing.type: Easing.InOutSine }
                                NumberAnimation { from: 0.3; to: 1.0; duration: 650; easing.type: Easing.InOutSine }
                            }
                        }

                        Text {
                            Layout.fillWidth: true
                            text: modelData.name
                            font.family: Theme.uiFont
                            font.pixelSize: 13
                            font.weight: (vmRow.isSelected || !vmRow.isStopped) ? Font.Medium : Font.Normal
                            color: (vmRow.isSelected || !vmRow.isStopped || vmRowMouse.containsMouse)
                                ? Theme.foreground
                                : Qt.alpha(Theme.foreground, 0.62)
                            elide: Text.ElideRight
                        }

                        Text {
                            visible: vmRow.trailText.length > 0
                            text: vmRow.trailText
                            font.family: Theme.uiFont
                            font.pixelSize: 11
                            font.weight: vmRow.trailText === "scratch" ? Font.Normal : Font.Medium
                            color: vmRow.vmState === "error"
                                ? Theme.red
                                : (vmRow.trailText === "scratch" ? Theme.muted : Theme.yellow)
                        }
                    }
                }
            }

            Text {
                anchors.centerIn: parent
                width: parent.width - 40
                visible: App.vms.length === 0 && (App.connected || App.loading)
                text: App.connected ? "No instances yet" : "Connecting…"
                horizontalAlignment: Text.AlignHCenter
                wrapMode: Text.WordWrap
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
            }
        }

        OmDivider { Layout.fillWidth: true }

        // Footer
        ColumnLayout {
            Layout.fillWidth: true
            Layout.margins: 8
            spacing: 2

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
