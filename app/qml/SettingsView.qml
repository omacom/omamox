import QtQuick
import QtQuick.Layouts

OmPage {
    id: root

    signal openAddHost()
    signal openEditHost(var hostData)

    property bool defaultsDirty: false
    property bool syncingDefaults: false
    property bool savedVisible: false
    property string selectedChannel: ""
    property string lastHostId: App.activeHostId
    readonly property int poolTarget: App.pool.target || 0

    function channelLabel(ch) {
        var c = String(ch || "").toLowerCase()
        if (c === "stable") return "Stable"
        if (c === "rc") return "RC"
        if (c === "edge" || c === "dev") return "Edge"
        return ""
    }

    function intOrZero(text) {
        var n = parseInt(String(text || "").trim(), 10)
        return isNaN(n) || n < 0 ? 0 : n
    }

    function gbToMb(text) {
        var n = parseFloat(String(text || "").trim())
        return isNaN(n) || n <= 0 ? 0 : Math.round(n * 1024)
    }

    function mbToGbText(mb) {
        if (!mb || mb <= 0) return ""
        var gb = mb / 1024
        return (mb % 1024 === 0) ? String(gb) : String(Math.round(gb * 10) / 10)
    }

    function poolTemplateName() {
        var configured = App.pool.image || ""
        for (var i = 0; i < App.baseTemplates.length; ++i) {
            if (App.baseTemplates[i].name === configured) return configured
        }
        return App.baseTemplates.length > 0 ? App.baseTemplates[0].name : ""
    }

    function syncDefaultsFromApp() {
        syncingDefaults = true
        selectedChannel = App.defaults.cloud_channel || ""
        isoSwitch.checked = App.defaults.isolate_network === true
        autoStartSwitch.checked = App.defaults.default_auto_start === true
        defaultVcpusField.text = (App.defaults.default_vcpus || 0) > 0 ? String(App.defaults.default_vcpus) : ""
        defaultMemField.text = mbToGbText(App.defaults.default_memory_mb || 0)
        defaultDiskField.text = (App.defaults.default_disk_gb || 0) > 0 ? String(App.defaults.default_disk_gb) : ""
        defaultCloudInitArea.text = App.defaults.default_cloud_init || ""
        defaultsDirty = false
        syncingDefaults = false
    }

    function scheduleSave() {
        if (syncingDefaults || !App.connected || !App.defaultsSupported) return
        defaultsDirty = true
        saveDebounce.restart()
    }

    function saveNow() {
        saveDebounce.stop()
        defaultsDirty = false
        if (syncingDefaults || !App.connected || !App.defaultsSupported) return
        App.saveDefaults({
            isolate_network: isoSwitch.checked,
            pure_tailscale_ssh: false,
            tailscale_accept_routes: !isoSwitch.checked,
            headless: false,
            default_auto_start: autoStartSwitch.checked,
            default_vcpus: intOrZero(defaultVcpusField.text),
            default_memory_mb: gbToMb(defaultMemField.text),
            default_disk_gb: intOrZero(defaultDiskField.text),
            host_mem_reserve_mb: App.defaults.host_mem_reserve_mb || 0,
            host_disk_reserve_gb: App.defaults.host_disk_reserve_gb || 0,
            max_vms: App.defaults.max_vms || 0,
            snapshot_keep: 0,
            default_cloud_init: defaultCloudInitArea.text,
            cloud_channel: root.selectedChannel
        })
        savedVisible = true
        savedFadeTimer.restart()
    }

    Timer {
        id: saveDebounce
        interval: 600
        onTriggered: root.saveNow()
    }

    Timer {
        id: savedFadeTimer
        interval: 1500
        onTriggered: root.savedVisible = false
    }

    Component.onCompleted: {
        warmSwitch.checked = poolTarget > 0
        syncDefaultsFromApp()
    }

    Connections {
        target: App
        function onDefaultsChanged() {
            if (!root.defaultsDirty) {
                syncDefaultsFromApp()
            }
        }
        function onPoolChanged() {
            warmSwitch.checked = root.poolTarget > 0
        }
        function onHostsChanged() {
            warmSwitch.checked = root.poolTarget > 0
            if (root.lastHostId !== App.activeHostId) {
                saveDebounce.stop()
                root.lastHostId = App.activeHostId
                syncDefaultsFromApp()
            }
        }
    }

    component SettingRow: Item {
        id: settingRow

        property string label: ""
        property string subtitle: ""
        property bool showDivider: true
        default property alias trailing: controlRow.data

        Layout.fillWidth: true
        implicitHeight: subtitle.length > 0 ? 58 : 44

        RowLayout {
            anchors.fill: parent
            spacing: 16

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 3

                Text {
                    Layout.fillWidth: true
                    text: settingRow.label
                    font.family: Theme.uiFont
                    font.pixelSize: 13
                    font.weight: Font.Medium
                    color: Theme.foreground
                    elide: Text.ElideRight
                }

                Text {
                    Layout.fillWidth: true
                    visible: settingRow.subtitle.length > 0
                    text: settingRow.subtitle
                    font.family: Theme.uiFont
                    font.pixelSize: 12
                    color: Theme.muted
                    elide: Text.ElideRight
                }
            }

            RowLayout {
                id: controlRow
                spacing: 8
            }
        }

        OmDivider {
            visible: settingRow.showDivider
            anchors.left: parent.left
            anchors.right: parent.right
            anchors.bottom: parent.bottom
        }
    }

    component CompactNumberField: OmTextField {
        implicitWidth: 56
        implicitHeight: 28
        leftPadding: 8
        rightPadding: 8
        horizontalAlignment: Text.AlignHCenter
        monospace: true
        font.pixelSize: 12
        enabled: App.connected && App.defaultsSupported
        onTextEdited: root.scheduleSave()
        onEditingFinished: if (root.defaultsDirty) root.saveNow()
    }

    component UnitLabel: Text {
        font.family: Theme.uiFont
        font.pixelSize: 12
        color: Theme.muted
    }

    Text {
        Layout.fillWidth: true
        text: "Settings"
        font.family: Theme.uiFont
        font.pixelSize: 20
        font.weight: Font.DemiBold
        color: Theme.foreground
    }

    // Hypervisors
    OmSectionHeader {
        Layout.topMargin: 32
        title: "Hypervisors"

        OmButton {
            text: "Add Host"
            glyph: "plus"
            compact: true
            onClicked: root.openAddHost()
        }
    }

    Repeater {
        model: App.hosts
        delegate: OmListRow {
            required property var modelData
            readonly property bool active: modelData.id === App.activeHostId

            title: modelData.name
            tag: active ? "Active" : ""
            tagTone: Theme.green
            detail: modelData.isLocal ? "This machine" : (modelData.sshHost || modelData.url || "")

            OmButton {
                visible: !active
                text: "Connect"
                compact: true
                onClicked: App.selectHost(modelData.id)
            }

            OmButton {
                visible: !modelData.isLocal
                text: "Edit"
                variant: "ghost"
                compact: true
                onClicked: root.openEditHost(modelData)
            }

            OmButton {
                visible: !modelData.isLocal
                text: "Remove"
                variant: "ghost"
                destructive: true
                compact: true
                onClicked: App.removeHost(modelData.id)
            }
        }
    }

    // Per-host settings
    OmSectionHeader {
        Layout.topMargin: 40
        title: "On " + (App.activeHost.name || "Local")

        Text {
            text: "Saved"
            font.family: Theme.uiFont
            font.pixelSize: 11
            color: Theme.muted
            opacity: root.savedVisible ? 1.0 : 0.0

            Behavior on opacity { NumberAnimation { duration: 180 } }
        }
    }

    SettingRow {
        visible: App.defaultsSupported
        label: "Omarchy channel"
        subtitle: {
            if (App.pullActive) {
                return "Pulling " + (App.pullName || "image") + "… " + Math.round(App.pullPercent) + "%"
            }
            if (root.selectedChannel === "") {
                var effective = root.channelLabel(App.imageUpdate.channel || App.imageUpdate.host_channel)
                return effective.length > 0 ? ("Follows this host · currently " + effective) : "Follows this host"
            }
            return "Base image updates hourly from " + root.channelLabel(root.selectedChannel)
        }

        OmSegmentedControl {
            id: channelControl
            enabled: App.connected && App.defaultsSupported
            model: [
                { value: "", label: "Auto" },
                { value: "stable", label: "Stable" },
                { value: "rc", label: "RC" },
                { value: "edge", label: "Edge" }
            ]
            value: root.selectedChannel
            onActivated: function(val) {
                root.selectedChannel = val
                root.saveNow()
            }
        }
    }

    SettingRow {
        label: "Warm standby"
        subtitle: "Keep one Tiny VM booted for instant launches."

        Text {
            readonly property int ready: App.pool.ready || 0
            readonly property int warming: App.pool.warming || 0
            visible: text.length > 0
            text: ready > 0
                ? (ready + " of " + root.poolTarget + " ready")
                : (warming > 0 ? "Warming…" : "")
            font.family: Theme.uiFont
            font.pixelSize: 12
            color: ready > 0 ? Theme.green : Theme.yellow
        }

        OmSwitch {
            id: warmSwitch
            enabled: App.connected
            onToggled: App.setPoolTarget(checked ? 1 : 0, root.poolTemplateName())
        }
    }

    // Unsupported daemon notice
    Text {
        Layout.fillWidth: true
        Layout.topMargin: 20
        visible: !App.defaultsSupported
        text: "Update Omamox on " + (App.activeHost.name || "Local") + " to change these."
        font.family: Theme.uiFont
        font.pixelSize: 12
        color: Theme.muted
        wrapMode: Text.WordWrap
    }

    // New VMs sub-section
    ColumnLayout {
        Layout.fillWidth: true
        Layout.topMargin: 28
        visible: App.defaultsSupported
        spacing: 0

        RowLayout {
            Layout.fillWidth: true
            Layout.bottomMargin: 10
            spacing: 10

            Text {
                text: "New VMs"
                font.family: Theme.uiFont
                font.pixelSize: 12
                font.weight: Font.DemiBold
                color: Theme.muted
            }

            Item { Layout.fillWidth: true }
        }

        OmDivider { Layout.fillWidth: true }

        SettingRow {
            label: "Size"

            CompactNumberField {
                id: defaultVcpusField
                placeholderText: "auto"
            }
            UnitLabel { text: "vCPU" }

            CompactNumberField {
                id: defaultMemField
                Layout.leftMargin: 6
                placeholderText: "auto"
            }
            UnitLabel { text: "GB" }

            CompactNumberField {
                id: defaultDiskField
                Layout.leftMargin: 6
                placeholderText: "auto"
            }
            UnitLabel { text: "GB disk" }
        }

        SettingRow {
            label: "Start on boot"

            OmSwitch {
                id: autoStartSwitch
                enabled: App.connected && App.defaultsSupported
                onToggled: root.saveNow()
            }
        }

        SettingRow {
            label: "Isolate from local network"

            OmSwitch {
                id: isoSwitch
                enabled: App.connected && App.defaultsSupported
                onToggled: root.saveNow()
            }
        }

        OmField {
            Layout.fillWidth: true
            Layout.topMargin: 18
            label: "Setup script"
            hint: "#cloud-config or #!/bin/bash"

            OmTextArea {
                id: defaultCloudInitArea
                Layout.fillWidth: true
                minimumHeight: 130
                enabled: App.connected && App.defaultsSupported
                placeholderText: "#cloud-config\npackages:\n  - ripgrep\n  - fd"
                onTextChanged: root.scheduleSave()
            }
        }
    }
}
