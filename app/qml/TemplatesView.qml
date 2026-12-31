import QtQuick
import QtQuick.Layouts

OmPage {
    id: root

    signal newVmFromTemplate(string imageName, string imageKind)

    component ImageSection: ColumnLayout {
        id: section

        property string title: ""
        property var images: []
        signal newVm(var image)

        Layout.fillWidth: true
        Layout.topMargin: 32
        visible: images.length > 0
        spacing: 0

        OmSectionHeader { title: section.title }

        Repeater {
            model: section.images
            delegate: OmListRow {
                required property var modelData

                title: modelData.name || ""
                detail: {
                    var parts = [App.formatBytes(modelData.size_bytes || 0)]
                    if (modelData.virtual_size && modelData.virtual_size !== modelData.size_bytes) {
                        parts.push(App.formatBytes(modelData.virtual_size) + " virtual")
                    }
                    if (modelData.kind !== "iso") parts.push(modelData.format || "qcow2")
                    if (modelData.description) parts.push(modelData.description)
                    return parts.join(" · ")
                }

                OmButton {
                    text: "New VM"
                    compact: true
                    onClicked: section.newVm(modelData)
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
                text: "Base templates and installer ISOs on " + (App.activeHost.name || "Local")
                font.family: Theme.uiFont
                font.pixelSize: 13
                color: Theme.muted
                elide: Text.ElideRight
            }
        }

        OmButton {
            text: App.pullActive ? ("Pulling " + Math.round(App.pullPercent) + "%") : "Pull Omarchy Cloud"
            variant: "primary"
            enabled: !App.pullActive
            onClicked: App.pullImage("omarchy-cloud")
        }
    }

    Rectangle {
        Layout.fillWidth: true
        Layout.topMargin: 16
        visible: App.imageUpdate.available === true && !App.pullActive
        implicitHeight: updateRow.implicitHeight + 24
        radius: 8
        color: Qt.alpha(Theme.accent, 0.08)
        border.width: 1
        border.color: Qt.alpha(Theme.accent, 0.25)

        RowLayout {
            id: updateRow
            anchors.fill: parent
            anchors.margins: 12
            spacing: 12

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 2

                Text {
                    Layout.fillWidth: true
                    text: "Update available: " + (App.imageUpdate.latest_name || ("omarchy-cloud-" + (App.imageUpdate.latest_version || "")))
                    font.family: Theme.uiFont
                    font.pixelSize: 13
                    font.weight: Font.Medium
                    color: Theme.foreground
                    elide: Text.ElideRight
                }

                Text {
                    Layout.fillWidth: true
                    text: {
                        var parts = []
                        if (App.imageUpdate.current_name) parts.push("Installed: " + App.imageUpdate.current_name)
                        if (App.imageUpdate.size_bytes > 0) parts.push(App.formatBytes(App.imageUpdate.size_bytes))
                        return parts.join(" · ")
                    }
                    visible: text.length > 0
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                    elide: Text.ElideRight
                }
            }

            OmButton {
                text: "Update"
                variant: "primary"
                compact: true
                enabled: !App.pullActive
                onClicked: App.pullImageUpdate()
            }
        }
    }

    Rectangle {
        Layout.fillWidth: true
        Layout.topMargin: 16
        visible: App.pullActive
        implicitHeight: pullCol.implicitHeight + 24
        radius: 8
        color: Qt.alpha(Theme.accent, 0.08)
        border.width: 1
        border.color: Qt.alpha(Theme.accent, 0.25)

        ColumnLayout {
            id: pullCol
            anchors.fill: parent
            anchors.margins: 12
            spacing: 8

            RowLayout {
                Layout.fillWidth: true

                Text {
                    Layout.fillWidth: true
                    text: "Pulling " + (App.pullName || "omarchy-cloud") + "…"
                    font.family: Theme.uiFont
                    font.pixelSize: 13
                    font.weight: Font.Medium
                    color: Theme.foreground
                }

                Text {
                    text: App.pullBytesTotal > 0
                        ? (App.formatBytes(App.pullBytesDone) + " / " + App.formatBytes(App.pullBytesTotal) + " · " + Math.round(App.pullPercent) + "%")
                        : (Math.round(App.pullPercent) + "%")
                    font.family: Theme.monoFont
                    font.pixelSize: 12
                    color: Theme.muted
                }
            }

            Rectangle {
                Layout.fillWidth: true
                implicitHeight: 5
                radius: 2.5
                color: Qt.alpha(Theme.foreground, 0.12)

                Rectangle {
                    height: parent.height
                    radius: parent.radius
                    width: Math.max(0, Math.min(parent.width, parent.width * (App.pullPercent / 100.0)))
                    color: Theme.accent
                }
            }
        }
    }

    ImageSection {
        title: "Base Templates"
        images: App.baseTemplates
        onNewVm: function(image) { root.newVmFromTemplate(image.name, image.kind || "base") }
    }

    ImageSection {
        title: "Installer ISOs"
        images: App.installerIsos
        onNewVm: function(image) { root.newVmFromTemplate(image.name, "iso") }
    }

    ColumnLayout {
        Layout.fillWidth: true
        Layout.topMargin: 32
        visible: App.images.length === 0
        spacing: 12

        OmDivider { Layout.fillWidth: true }

        Text {
            Layout.fillWidth: true
            Layout.topMargin: 36
            text: "No templates or ISOs on this host"
            horizontalAlignment: Text.AlignHCenter
            font.family: Theme.uiFont
            font.pixelSize: 14
            color: Theme.foreground
        }

        Text {
            Layout.fillWidth: true
            text: "Pull the Omarchy Cloud base image (~2.4 GB), or save any VM as a template."
            horizontalAlignment: Text.AlignHCenter
            wrapMode: Text.WordWrap
            font.family: Theme.uiFont
            font.pixelSize: 13
            color: Theme.muted
        }

        OmButton {
            Layout.alignment: Qt.AlignHCenter
            Layout.topMargin: 6
            text: App.pullActive ? ("Pulling… " + Math.round(App.pullPercent) + "%") : "Pull Omarchy Cloud"
            variant: "primary"
            enabled: !App.pullActive
            onClicked: App.pullImage("omarchy-cloud")
        }
    }
}
