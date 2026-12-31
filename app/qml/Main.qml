import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

ApplicationWindow {
    id: win

    visible: true
    width: 1280
    height: 820
    minimumWidth: 920
    minimumHeight: 600
    title: "Omamox — " + (App.activeHost.name || "Local")
    color: Theme.background

    palette.mid: Qt.alpha(Theme.foreground, 0.2)   // scroll bars
    palette.dark: Qt.alpha(Theme.foreground, 0.35)

    property string currentSection: "vm" // "vm" | "templates" | "settings"
    property string pendingDeleteVm: ""
    property bool pendingDeleteRunning: false

    Connections {
        target: App
        function onVmCreated(name) {
            win.currentSection = "vm"
        }
        function onStartupOptionsChanged() {
            win.applyStartupOptions()
        }
    }

    function applyStartupOptions() {
        if (App.startupOpenTemplates) {
            App.consumeStartupOpenTemplates()
            win.currentSection = "templates"
        }
        if (App.startupOpenNew) {
            App.consumeStartupOpenNew()
            newVmDialog.openWithDefaults("", "base")
        }
    }

    Component.onCompleted: applyStartupOptions()

    RowLayout {
        anchors.fill: parent
        spacing: 0

        Sidebar {
            id: sidebar
            Layout.preferredWidth: 236
            Layout.fillHeight: true
            currentSection: win.currentSection
            onOpenNewVm: newVmDialog.openWithDefaults("", "base")
            onOpenAddHost: hostDialog.openAdd()
            onSectionSelected: function(sec) {
                win.currentSection = sec
            }
        }

        Item {
            Layout.fillWidth: true
            Layout.fillHeight: true

            // VM Detail View
            VmDetailView {
                anchors.fill: parent
                visible: win.currentSection === "vm" && App.selectedVmName.length > 0
                onRequestSaveAsTemplate: function(vmName) {
                    sealDialog.openForVm(vmName)
                }
                onRequestDeleteVm: function(vmName, running) {
                    win.pendingDeleteVm = vmName
                    win.pendingDeleteRunning = running
                    deleteConfirmDialog.open()
                }
            }

            // Empty State when no VM selected
            ColumnLayout {
                anchors.centerIn: parent
                width: Math.min(420, parent.width - 64)
                spacing: 8
                visible: win.currentSection === "vm" && App.selectedVmName.length === 0

                Text {
                    Layout.fillWidth: true
                    text: App.connected
                        ? "Virtual Omarchy"
                        : (App.loading ? ("Connecting to " + (App.activeHost.name || "host") + "…") : "Hypervisor disconnected")
                    horizontalAlignment: Text.AlignHCenter
                    font.family: Theme.uiFont
                    font.pixelSize: 18
                    font.weight: Font.DemiBold
                    color: Theme.foreground
                }

                Text {
                    Layout.fillWidth: true
                    text: App.connected
                        ? (App.vms.length > 0
                           ? "Select an instance from the sidebar or launch a new one."
                           : "No virtual machines yet on " + (App.activeHost.name || "this host") + ".")
                        : (App.connectionError.length > 0
                           ? App.connectionError
                           : "Start the local daemon (omamox daemon) or switch to a remote hypervisor.")
                    horizontalAlignment: Text.AlignHCenter
                    wrapMode: Text.WordWrap
                    font.family: Theme.uiFont
                    font.pixelSize: 13
                    lineHeight: 1.25
                    color: Theme.muted
                }

                RowLayout {
                    Layout.alignment: Qt.AlignHCenter
                    Layout.topMargin: 12
                    spacing: 8

                    OmButton {
                        visible: App.connected
                        text: "New VM"
                        glyph: "plus"
                        variant: "primary"
                        onClicked: newVmDialog.openWithDefaults("", "base")
                    }

                    OmButton {
                        visible: !App.connected
                        text: "Retry Connection"
                        variant: "primary"
                        onClicked: App.refreshAll()
                    }

                    OmButton {
                        text: "Manage Hosts"
                        onClicked: win.currentSection = "settings"
                    }
                }
            }

            // Templates View
            TemplatesView {
                anchors.fill: parent
                visible: win.currentSection === "templates"
                onNewVmFromTemplate: function(imageName, imageKind) {
                    newVmDialog.openWithDefaults(imageName, imageKind)
                }
            }

            // Settings & Defaults View
            SettingsView {
                anchors.fill: parent
                visible: win.currentSection === "settings"
                onOpenAddHost: hostDialog.openAdd()
                onOpenEditHost: function(hostData) {
                    hostDialog.openEdit(hostData)
                }
            }

            // Busy pill (bottom-left of main pane)
            OmSurface {
                visible: App.busyAction.length > 0
                anchors.left: parent.left
                anchors.bottom: parent.bottom
                anchors.margins: 16
                implicitWidth: busyRow.implicitWidth + 26
                implicitHeight: 34

                RowLayout {
                    id: busyRow
                    anchors.centerIn: parent
                    spacing: 9

                    OmDot {
                        tone: Theme.accent

                        SequentialAnimation on opacity {
                            running: App.busyAction.length > 0
                            loops: Animation.Infinite
                            NumberAnimation { from: 1; to: 0.25; duration: 600; easing.type: Easing.InOutSine }
                            NumberAnimation { from: 0.25; to: 1; duration: 600; easing.type: Easing.InOutSine }
                        }
                    }

                    Text {
                        text: App.busyAction
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        color: Theme.foreground
                    }
                }
            }

            // Floating Toast notification (bottom-right)
            OmSurface {
                visible: App.toastMessage.length > 0
                anchors.right: parent.right
                anchors.bottom: parent.bottom
                anchors.margins: 16
                width: Math.min(460, toastRow.implicitWidth + 22)
                implicitHeight: 34

                RowLayout {
                    id: toastRow
                    anchors.fill: parent
                    anchors.leftMargin: 13
                    anchors.rightMargin: 5
                    spacing: 9

                    OmDot { tone: App.toastIsError ? Theme.red : Theme.green }

                    Text {
                        Layout.fillWidth: true
                        text: App.toastMessage
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        color: Theme.foreground
                        elide: Text.ElideRight
                    }

                    OmButton {
                        implicitHeight: 24
                        glyph: "close"
                        variant: "ghost"
                        muted: true
                        onClicked: App.clearToast()
                    }
                }
            }
        }
    }

    // Modal Dialogs
    NewVmDialog {
        id: newVmDialog
    }

    HostDialog {
        id: hostDialog
    }

    SealTemplateDialog {
        id: sealDialog
    }

    OmDialog {
        id: deleteConfirmDialog

        width: 400
        title: "Delete " + win.pendingDeleteVm + "?"
        description: win.pendingDeleteRunning
            ? "This instance is currently running. Deleting it will force-stop the VM and permanently remove its disk and snapshots."
            : "This will permanently remove the VM disk and all its snapshots."

        onAccepted: App.deleteVm(win.pendingDeleteVm, win.pendingDeleteRunning)

        actions: [
            OmButton {
                text: "Cancel"
                onClicked: deleteConfirmDialog.reject()
            },
            OmButton {
                text: win.pendingDeleteRunning ? "Force Delete" : "Delete VM"
                destructive: true
                onClicked: deleteConfirmDialog.accept()
            }
        ]
    }
}
