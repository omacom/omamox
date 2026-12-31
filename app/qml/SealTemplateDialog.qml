import QtQuick
import QtQuick.Layouts

OmDialog {
    id: dlg

    property string sourceVmName: ""
    readonly property bool valid: tplNameField.text.trim().length > 0

    function openForVm(vmName) {
        sourceVmName = vmName
        tplNameField.text = vmName + "-template"
        tplDescField.text = ""
        open()
    }

    width: Math.min(440, parent ? parent.width - 48 : 440)
    title: "Save " + sourceVmName + " as Template"
    description: "Seals the VM disk into a reusable copy-on-write base template. A running VM is prepped and shut down cleanly first."
    initialFocusItem: tplNameField
    onOpened: {
        tplNameField.forceActiveFocus()
        tplNameField.selectAll()
    }

    onAccepted: App.sealVm(sourceVmName, tplNameField.text, tplDescField.text)

    contentItem: ColumnLayout {
        spacing: 14

        OmField {
            Layout.topMargin: 4
            label: "Template name"

            OmTextField {
                id: tplNameField
                Layout.fillWidth: true
                placeholderText: "e.g. team-devbox"
                onAccepted: if (dlg.valid) dlg.accept()
            }
        }

        OmField {
            label: "Description"

            OmTextField {
                id: tplDescField
                Layout.fillWidth: true
                placeholderText: "Omarchy Cloud + dev tools"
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
            text: "Save Template"
            variant: "primary"
            enabled: dlg.valid
            onClicked: dlg.accept()
        }
    ]
}
