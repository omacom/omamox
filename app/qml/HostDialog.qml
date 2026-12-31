import QtQuick
import QtQuick.Layouts

OmDialog {
    id: dlg

    property string editHostId: ""
    readonly property bool valid: sshHostField.text.trim().length > 0

    function openAdd() {
        editHostId = ""
        sshHostField.text = ""
        hostNameField.text = ""
        open()
    }

    function openEdit(hostData) {
        editHostId = hostData.id || ""
        sshHostField.text = hostData.sshHost || ""
        hostNameField.text = hostData.name || ""
        open()
    }

    width: Math.min(420, parent ? parent.width - 48 : 420)
    title: editHostId.length > 0 ? "Edit Remote Host" : "Add Remote Host"
    description: "Connect over SSH to another machine running Omamox."
    initialFocusItem: sshHostField

    onAccepted: {
        if (editHostId.length > 0) {
            App.updateHost(editHostId, sshHostField.text, hostNameField.text)
        } else {
            App.addHost(sshHostField.text, hostNameField.text)
        }
    }

    contentItem: ColumnLayout {
        spacing: 14

        OmField {
            label: "SSH host"

            OmTextField {
                id: sshHostField
                Layout.fillWidth: true
                monospace: true
                placeholderText: "mbu-fd or user@host"
                onAccepted: if (dlg.valid) dlg.accept()
            }
        }

        OmField {
            label: "Name"

            OmTextField {
                id: hostNameField
                Layout.fillWidth: true
                placeholderText: "Derived from host if blank"
                onAccepted: if (dlg.valid) dlg.accept()
            }
        }
    }

    actions: [
        OmButton {
            text: "Cancel"
            onClicked: dlg.reject()
        },
        OmButton {
            text: dlg.editHostId.length > 0 ? "Save Host" : "Add Host"
            variant: "primary"
            enabled: dlg.valid
            onClicked: dlg.accept()
        }
    ]
}
