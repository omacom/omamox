import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

OmPage {
    id: root

    signal newVmFromTemplate(string imageName, string imageKind)

    readonly property var mergedImages: (App.baseTemplates || []).concat(App.installerIsos || [])
    readonly property bool hasUpdate: !App.pullActive && App.imageUpdate.available === true
    readonly property string activeChannel: String(App.imageUpdate.channel || App.defaults.cloud_channel || "").toLowerCase()

    function imageTrack(img) {
        return (img && img.cloud_track) ? String(img.cloud_track) : ""
    }

    function hasChannel(track) {
        var list = App.baseTemplates || []
        for (var i = 0; i < list.length; ++i) {
            if (imageTrack(list[i]) === track) return true
        }
        return false
    }

    function displayTitle(img) {
        var track = imageTrack(img)
        if (track === "stable") return "Omarchy Stable"
        if (track === "rc") return "Omarchy RC"
        if (track === "edge") return "Omarchy Edge"
        return img.name || ""
    }

    function imageVersion(img) {
        var name = String(img.name || "")
        if (name.toLowerCase().startsWith("omarchy-cloud-")) {
            return name.slice("omarchy-cloud-".length)
        }
        return ""
    }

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
            visible: !(root.hasChannel("stable") && root.hasChannel("rc") && root.hasChannel("edge"))
            enabled: App.connected && !App.pullActive
            text: "Pull Omarchy Cloud"
            variant: App.baseTemplates.length === 0 ? "primary" : "secondary"
            down: pressed || pullMenu.visible
            onClicked: pullMenu.visible ? pullMenu.close() : pullMenu.open()

            OmMenu {
                id: pullMenu
                x: parent.width - width
                y: parent.height + 6
                closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutsideParent

                OmMenuItem {
                    text: "Stable"
                    shortcut: root.hasChannel("stable") ? "✓" : ""
                    enabled: !root.hasChannel("stable")
                    onTriggered: App.pullImage("omarchy-cloud-stable")
                }
                OmMenuItem {
                    text: "RC"
                    shortcut: root.hasChannel("rc") ? "✓" : ""
                    enabled: !root.hasChannel("rc")
                    onTriggered: App.pullImage("omarchy-cloud-rc")
                }
                OmMenuItem {
                    text: "Edge"
                    shortcut: root.hasChannel("edge") ? "✓" : ""
                    enabled: !root.hasChannel("edge")
                    onTriggered: App.pullImage("omarchy-cloud-edge")
                }
            }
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
            required property int index
            required property var modelData
            readonly property bool isWarm: modelData.name === App.pool.image && (App.pool.target || 0) > 0
            readonly property bool isIso: modelData.kind === "iso"
            readonly property string track: root.imageTrack(modelData)
            readonly property bool isDefault: !isIso && index === 0 && track.length > 0 && (root.activeChannel.length === 0 || track === root.activeChannel)

            title: root.displayTitle(modelData)
            monoTitle: track.length === 0
            tag: isWarm ? "Warm" : (isIso ? "ISO" : "")
            tagTone: isWarm ? Theme.green : Theme.muted
            detail: {
                var parts = []
                if (track.length > 0) {
                    var ver = root.imageVersion(modelData)
                    if (ver.length > 0) parts.push(ver)
                    if (isDefault) parts.push("default")
                    parts.push(App.formatBytes(modelData.size_bytes || 0))
                } else {
                    parts.push(App.formatBytes(modelData.size_bytes || 0))
                    if (modelData.virtual_size && modelData.virtual_size !== modelData.size_bytes) {
                        parts.push(App.formatBytes(modelData.virtual_size) + " disk")
                    }
                    if (modelData.description) parts.push(modelData.description)
                }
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
