import QtQuick
import QtQuick.Layouts

OmPage {
    id: root

    signal newVmFromTemplate(string imageName, string imageKind)

    readonly property var mergedImages: (App.baseTemplates || []).concat(App.installerIsos || [])
    readonly property bool hasUpdate: !App.pullActive && App.imageUpdate.available === true

    RowLayout {
        Layout.fillWidth: true
        spacing: 16

        ColumnLayout {
            Layout.fillWidth: true
            spacing: 4

            Text {
                Layout.fillWidth: true
                text: "Templates"
                font.family: Theme.uiFont
                font.pixelSize: 20
                font.weight: Font.DemiBold
                color: Theme.foreground
            }

            Text {
                Layout.fillWidth: true
                text: "Images on " + (App.activeHost.name || "Local") + ". Start a new VM from any of them."
                font.family: Theme.uiFont
                font.pixelSize: 13
                color: Theme.muted
                elide: Text.ElideRight
            }
        }

        OmButton {
            visible: App.baseTemplates.length === 0 && !App.pullActive
            text: "Pull Omarchy Cloud"
            variant: "primary"
            onClicked: App.pullImage("omarchy-cloud")
        }
    }

    // Status slot (pull progress or update available) + divider/progress hairline
    ColumnLayout {
        Layout.fillWidth: true
        Layout.topMargin: 24
        spacing: 0

        RowLayout {
            Layout.fillWidth: true
            Layout.bottomMargin: 10
            visible: App.pullActive
            spacing: 12

            Text {
                Layout.fillWidth: true
                text: "Pulling " + (App.pullName || "omarchy-cloud")
                font.family: Theme.uiFont
                font.pixelSize: 13
                font.weight: Font.Medium
                color: Theme.foreground
                elide: Text.ElideRight
            }

            Text {
                text: {
                    var pct = Math.round(App.pullPercent) + "%"
                    if (App.pullBytesTotal <= 0) return pct
                    var total = App.formatBytes(App.pullBytesTotal)
                    var done = App.formatBytes(App.pullBytesDone)
                    var sp = total.lastIndexOf(" ")
                    var unit = sp > 0 ? total.slice(sp) : ""
                    if (unit.length > 0 && done.endsWith(unit)) done = done.slice(0, -unit.length)
                    return done + " / " + total + " · " + pct
                }
                font.family: Theme.monoFont
                font.pixelSize: 12
                color: Theme.muted
            }
        }

        RowLayout {
            Layout.fillWidth: true
            Layout.bottomMargin: 10
            visible: root.hasUpdate
            spacing: 12

            Text {
                Layout.fillWidth: true
                text: {
                    var name = App.imageUpdate.latest_name || ("omarchy-cloud-" + (App.imageUpdate.latest_version || ""))
                    var size = App.imageUpdate.size_bytes > 0 ? (" · " + App.formatBytes(App.imageUpdate.size_bytes)) : ""
                    return name + " available" + size
                }
                font.family: Theme.uiFont
                font.pixelSize: 13
                color: Theme.foreground
                elide: Text.ElideRight
            }

            OmButton {
                text: "Update"
                variant: "primary"
                compact: true
                onClicked: App.pullImageUpdate()
            }
        }

        Rectangle {
            Layout.fillWidth: true
            implicitHeight: App.pullActive ? 2 : 1
            color: Theme.border

            Rectangle {
                visible: App.pullActive
                height: parent.height
                width: Math.max(0, Math.min(parent.width, parent.width * (App.pullPercent / 100.0)))
                color: Theme.accent
            }
        }
    }

    // Merged templates + ISOs list
    Repeater {
        model: root.mergedImages
        delegate: OmListRow {
            required property var modelData
            readonly property bool isWarm: modelData.name === App.pool.image && (App.pool.target || 0) > 0
            readonly property bool isIso: modelData.kind === "iso"

            title: modelData.name || ""
            monoTitle: true
            tag: isWarm ? "Warm" : (isIso ? "ISO" : "")
            tagTone: isWarm ? Theme.green : Theme.muted
            detail: {
                var parts = [App.formatBytes(modelData.size_bytes || 0)]
                if (modelData.virtual_size && modelData.virtual_size !== modelData.size_bytes) {
                    parts.push(App.formatBytes(modelData.virtual_size) + " disk")
                }
                if (modelData.description) parts.push(modelData.description)
                return parts.join(" · ")
            }

            OmButton {
                text: "New VM"
                compact: true
                onClicked: root.newVmFromTemplate(modelData.name, isIso ? "iso" : "base")
            }

            OmButton {
                text: "Delete"
                variant: "ghost"
                destructive: true
                compact: true
                onClicked: App.deleteImage(modelData.name)
            }
        }
    }

    // Hairline empty row
    Item {
        Layout.fillWidth: true
        implicitHeight: 58
        visible: App.images.length === 0

        Text {
            anchors.verticalCenter: parent.verticalCenter
            anchors.left: parent.left
            anchors.right: parent.right
            text: "No templates yet. Pull Omarchy Cloud (about 2.4 GB) or save any VM as a template."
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
