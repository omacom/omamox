import QtQuick
import QtQuick.Layouts

OmPage {
    id: root

    signal openAddHost()
    signal openEditHost(var hostData)

    property bool defaultsDirty: false
    property bool syncingDefaults: false
    property string lastHostId: App.activeHostId
    readonly property int poolTarget: App.pool.target || 0

    function intOrZero(text) {
        var n = parseInt(String(text || "").trim(), 10)
        return isNaN(n) || n < 0 ? 0 : n
    }

    function syncDefaultsFromApp() {
        syncingDefaults = true
        isoCheck.checked = App.defaults.isolate_network === true
        pureTsCheck.checked = App.defaults.pure_tailscale_ssh === true
        acceptRoutesCheck.checked = App.defaults.tailscale_accept_routes !== false
        headlessDefaultCheck.checked = App.defaults.headless === true
        autoStartDefaultCheck.checked = App.defaults.default_auto_start === true
        defaultVcpusField.text = (App.defaults.default_vcpus || 0) > 0 ? String(App.defaults.default_vcpus) : ""
        defaultMemField.text = (App.defaults.default_memory_mb || 0) > 0 ? String(App.defaults.default_memory_mb) : ""
        defaultDiskField.text = (App.defaults.default_disk_gb || 0) > 0 ? String(App.defaults.default_disk_gb) : ""
        memReserveField.text = (App.defaults.host_mem_reserve_mb || 0) > 0 ? String(App.defaults.host_mem_reserve_mb) : ""
        diskReserveField.text = (App.defaults.host_disk_reserve_gb || 0) > 0 ? String(App.defaults.host_disk_reserve_gb) : ""
        maxVmsField.text = (App.defaults.max_vms || 0) > 0 ? String(App.defaults.max_vms) : ""
        snapKeepField.text = (App.defaults.snapshot_keep || 0) > 0 ? String(App.defaults.snapshot_keep) : ""
        defaultCloudInitArea.text = App.defaults.default_cloud_init || ""
        defaultsDirty = false
        syncingDefaults = false
    }

    Component.onCompleted: syncDefaultsFromApp()

    Connections {
        target: App
        function onDefaultsChanged() {
            if (!root.defaultsDirty) {
                syncDefaultsFromApp()
            }
        }
        function onHostsChanged() {
            if (root.lastHostId !== App.activeHostId) {
                root.lastHostId = App.activeHostId
                syncDefaultsFromApp()
            }
        }
    }

    Text {
        Layout.fillWidth: true
        text: "Settings"
        font.family: Theme.uiFont
        font.pixelSize: 20
        font.weight: Font.DemiBold
        color: Theme.foreground
    }

    // Hypervisor hosts
    OmSectionHeader {
        Layout.topMargin: 32
        title: "Hypervisors"
        description: "Local and remote Tailscale hosts, saved in ~/.config/omamox/hosts.json (mode 0600)."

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
            detail: modelData.isLocal
                ? "Local socket · $XDG_RUNTIME_DIR/omamox/omamoxd.sock"
                : (modelData.url
                   + (modelData.hasToken ? " · bearer token" : " · Tailscale Serve auth")
                   + (modelData.useTailscaleSsh === true ? " · tailscale ssh" : ""))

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

    // Selected host defaults (GET/PUT /api/v1/defaults)
    OmSectionHeader {
        Layout.topMargin: 40
        title: "New VM Defaults on " + (App.activeHost.name || "Local")
        description: App.defaultsSupported
            ? "Applied to every new VM launched on this hypervisor."
            : "This daemon does not expose /api/v1/defaults yet."

        OmButton {
            text: "Save Defaults"
            variant: "primary"
            compact: true
            enabled: App.connected && App.defaultsSupported
            onClicked: {
                root.defaultsDirty = false
                App.saveDefaults({
                    isolate_network: isoCheck.checked,
                    pure_tailscale_ssh: pureTsCheck.checked,
                    tailscale_accept_routes: acceptRoutesCheck.checked,
                    headless: headlessDefaultCheck.checked,
                    default_auto_start: autoStartDefaultCheck.checked,
                    default_vcpus: root.intOrZero(defaultVcpusField.text),
                    default_memory_mb: root.intOrZero(defaultMemField.text),
                    default_disk_gb: root.intOrZero(defaultDiskField.text),
                    host_mem_reserve_mb: root.intOrZero(memReserveField.text),
                    host_disk_reserve_gb: root.intOrZero(diskReserveField.text),
                    max_vms: root.intOrZero(maxVmsField.text),
                    snapshot_keep: root.intOrZero(snapKeepField.text),
                    default_cloud_init: defaultCloudInitArea.text
                })
            }
        }
    }

    ColumnLayout {
        Layout.fillWidth: true
        Layout.topMargin: 10
        spacing: 2

        OmCheckBox {
            id: isoCheck
            text: "Isolate guest network from host LAN and loopback"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }

        OmCheckBox {
            id: pureTsCheck
            text: "Pure Tailscale SSH (disable sshd and local port forwarding)"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }

        OmCheckBox {
            id: acceptRoutesCheck
            text: "Accept Tailscale subnet routes inside new VMs"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }

        OmCheckBox {
            id: headlessDefaultCheck
            text: "Headless by default (no virtual display / VNC)"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }

        OmCheckBox {
            id: autoStartDefaultCheck
            text: "Auto-start new VMs when the daemon boots"
            enabled: App.defaultsSupported
            onToggled: if (!root.syncingDefaults) root.defaultsDirty = true
        }
    }

    GridLayout {
        Layout.fillWidth: true
        Layout.topMargin: 14
        columns: 4
        columnSpacing: 10
        rowSpacing: 10

        OmField {
            Layout.fillWidth: true
            label: "Default vCPUs"
            OmTextField {
                id: defaultVcpusField
                Layout.fillWidth: true
                placeholderText: "preset"
                enabled: App.defaultsSupported
                onTextEdited: if (!root.syncingDefaults) root.defaultsDirty = true
            }
        }

        OmField {
            Layout.fillWidth: true
            label: "Default RAM (MB)"
            OmTextField {
                id: defaultMemField
                Layout.fillWidth: true
                placeholderText: "preset"
                enabled: App.defaultsSupported
                onTextEdited: if (!root.syncingDefaults) root.defaultsDirty = true
            }
        }

        OmField {
            Layout.fillWidth: true
            label: "Default Disk (GB)"
            OmTextField {
                id: defaultDiskField
                Layout.fillWidth: true
                placeholderText: "preset"
                enabled: App.defaultsSupported
                onTextEdited: if (!root.syncingDefaults) root.defaultsDirty = true
            }
        }

        OmField {
            Layout.fillWidth: true
            label: "Snapshots to keep"
            OmTextField {
                id: snapKeepField
                Layout.fillWidth: true
                placeholderText: "off"
                enabled: App.defaultsSupported
                onTextEdited: if (!root.syncingDefaults) root.defaultsDirty = true
            }
        }

        OmField {
            Layout.fillWidth: true
            label: "RAM Reserve (MB)"
            OmTextField {
                id: memReserveField
                Layout.fillWidth: true
                placeholderText: "off"
                enabled: App.defaultsSupported
                onTextEdited: if (!root.syncingDefaults) root.defaultsDirty = true
            }
        }

        OmField {
            Layout.fillWidth: true
            label: "Disk Reserve (GB)"
            OmTextField {
                id: diskReserveField
                Layout.fillWidth: true
                placeholderText: "off"
                enabled: App.defaultsSupported
                onTextEdited: if (!root.syncingDefaults) root.defaultsDirty = true
            }
        }

        OmField {
            Layout.fillWidth: true
            label: "Max VMs"
            OmTextField {
                id: maxVmsField
                Layout.fillWidth: true
                placeholderText: "unlimited"
                enabled: App.defaultsSupported
                onTextEdited: if (!root.syncingDefaults) root.defaultsDirty = true
            }
        }
    }

    OmField {
        Layout.topMargin: 14
        label: "Default cloud-init or setup script"

        OmTextArea {
            id: defaultCloudInitArea
            Layout.fillWidth: true
            minimumHeight: 130
            enabled: App.defaultsSupported
            placeholderText: "#cloud-config\npackages:\n  - ripgrep\n  - fd"
            onTextChanged: if (!root.syncingDefaults) root.defaultsDirty = true
        }
    }

    // Warm standby pool
    OmSectionHeader {
        Layout.topMargin: 40
        title: "Warm Standby"
        description: "Keep a pre-booted Tiny VM paused in memory for sub-second launches."

        Text {
            text: (App.pool.ready || 0) > 0
                ? ((App.pool.ready || 0) + " of " + root.poolTarget + " ready")
                : ((App.pool.warming || 0) > 0 ? "Warming…" : (root.poolTarget > 0 ? "On" : "Off"))
            font.family: Theme.uiFont
            font.pixelSize: 12
            color: (App.pool.ready || 0) > 0
                ? Theme.green
                : ((App.pool.warming || 0) > 0 ? Theme.yellow : Theme.muted)
        }

        OmButton {
            text: root.poolTarget > 0 ? "Turn Off" : "Keep 1 Warm"
            compact: true
            enabled: App.connected
            onClicked: {
                var img = ""
                var configured = App.pool.image || ""
                for (var i = 0; i < App.baseTemplates.length; ++i) {
                    if (App.baseTemplates[i].name === configured) {
                        img = configured
                        break
                    }
                }
                if (img === "" && App.baseTemplates.length > 0) {
                    img = App.baseTemplates[0].name
                }
                App.setPoolTarget(root.poolTarget > 0 ? 0 : 1, img)
            }
        }
    }
}
