import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

OmDialog {
    id: dlg

    property string sourceKind: "base" // "base" | "iso"
    property string selectedMode: "tiny" // "tiny" | "full"
    property string selectedPreset: "small"
    property string selectedRecipeName: ""
    property var selectedRecipePorts: []
    property bool advancedExpanded: false

    readonly property bool disposableMode: App.altHeld
    readonly property var sources: sourceKind === "iso" ? App.installerIsos : App.baseTemplates
    readonly property bool hasSelectedSource: sources.length > 0 && sourceCombo.currentIndex >= 0 && sourceCombo.currentIndex < sources.length
    readonly property bool hasHostSizingDefault: (App.defaults.default_vcpus || 0) > 0
                                                 || (App.defaults.default_memory_mb || 0) > 0
                                                 || (App.defaults.default_disk_gb || 0) > 0
    readonly property string presetSummary: {
        if (selectedPreset === "" && hasHostSizingDefault) {
            var v = App.defaults.default_vcpus || 2
            var m = App.defaults.default_memory_mb || 2048
            var d = App.defaults.default_disk_gb || 20
            var gb = (m % 1024 === 0) ? (m / 1024) : (m / 1024).toFixed(1)
            return v + " vCPU · " + gb + " GB · " + d + " GB disk (host default)"
        }
        for (var i = 0; i < App.presets.length; ++i) {
            var preset = App.presets[i]
            if (preset.name === selectedPreset) {
                return preset.vcpus + " vCPU · " + (preset.memory_mb / 1024) + " GB · " + preset.disk_gb + " GB disk"
            }
        }
        return ""
    }

    function applyRecipe(recipe) {
        if (selectedRecipeName === recipe.name) {
            selectedRecipeName = ""
            selectedRecipePorts = []
            cloudInitArea.text = App.defaults.default_cloud_init || ""
            return
        }
        selectedRecipeName = recipe.name || ""
        selectedRecipePorts = recipe.ports || []
        if (recipe.name && recipe.name.length > 0) {
            nameField.text = recipe.name
        }
        if (recipe.preset && recipe.preset.length > 0) {
            selectedPreset = recipe.preset
        }
        if (recipe.mode && (recipe.mode === "tiny" || recipe.mode === "full")) {
            selectedMode = recipe.mode
        }
        if (recipe.image && recipe.image.length > 0) {
            sourceKind = "base"
            var list = App.baseTemplates
            for (var i = 0; i < list.length; ++i) {
                if (list[i].name === recipe.image) {
                    sourceCombo.currentIndex = i
                    break
                }
            }
        }
        if (recipe.cloud_init && recipe.cloud_init.length > 0) {
            cloudInitArea.text = recipe.cloud_init
            advancedExpanded = true
        }
    }

    function openWithDefaults(preselectedImage, preselectedKind) {
        nameField.text = ""
        userField.text = "omarchy"
        passField.text = ""
        uefiCheck.checked = true
        advancedExpanded = (preselectedKind === "iso")
        selectedRecipeName = ""
        selectedRecipePorts = []

        isolateCheck.checked = App.defaults.isolate_network === true
        pureTsCheck.checked = App.defaults.pure_tailscale_ssh === true
        noAcceptRoutesCheck.checked = App.defaults.tailscale_accept_routes === false
        headlessCheck.checked = App.defaults.headless === true
        tsKeyField.text = ""
        cloudInitArea.text = App.defaults.default_cloud_init || ""

        sourceKind = (preselectedKind === "iso") ? "iso" : "base"
        selectedMode = "tiny"
        selectedPreset = hasHostSizingDefault ? "" : "small"

        sourceCombo.currentIndex = 0
        if (preselectedImage && preselectedImage.length > 0) {
            for (var i = 0; i < sources.length; ++i) {
                if (sources[i].name === preselectedImage) {
                    sourceCombo.currentIndex = i
                    break
                }
            }
        }
        App.refreshImages()
        open()
        nameField.forceActiveFocus()
    }

    component RecipeChip: Button {
        id: chip

        property bool active: false

        implicitHeight: 26
        horizontalPadding: 11
        verticalPadding: 0
        font.family: Theme.uiFont
        font.pixelSize: 12
        hoverEnabled: true

        contentItem: Text {
            text: chip.text
            font: chip.font
            color: Theme.foreground
            verticalAlignment: Text.AlignVCenter
        }

        background: Rectangle {
            radius: height / 2
            color: chip.active ? Qt.alpha(Theme.accent, 0.12)
                               : Qt.alpha(Theme.foreground, chip.down ? 0.12 : (chip.hovered ? 0.09 : 0.05))
            border.width: 1
            border.color: chip.active || chip.visualFocus ? Qt.alpha(Theme.accent, 0.7) : Theme.border

            Behavior on color { ColorAnimation { duration: 100 } }
            Behavior on border.color { ColorAnimation { duration: 100 } }
        }
    }

    width: Math.min(520, parent ? parent.width - 48 : 520)
    height: Math.min(implicitHeight, parent ? parent.height - 48 : implicitHeight)
    horizontalPadding: 0
    verticalPadding: 0
    headerDivider: scroll.contentItem.contentY > 0
    footerDivider: true
    title: "New Virtual Machine"

    Connections {
        target: App
        function onImagesChanged() {
            if (dlg.sources.length > 0 && (sourceCombo.currentIndex < 0 || sourceCombo.currentIndex >= dlg.sources.length)) {
                sourceCombo.currentIndex = 0
            }
        }
    }

    onAccepted: {
        if (!dlg.hasSelectedSource) {
            return
        }
        var chosen = dlg.sources[sourceCombo.currentIndex].name

        var params = {
            name: nameField.text.trim(),
            sourceKind: sourceKind,
            mode: selectedMode,
            preset: selectedPreset,
            uefi: uefiCheck.checked,
            username: userField.text.trim(),
            password: passField.text,
            ephemeral: dlg.disposableMode,
            startNow: true,
            isolateNetwork: isolateCheck.checked,
            pureTailscaleSsh: pureTsCheck.checked,
            tailscaleAcceptRoutes: !noAcceptRoutesCheck.checked,
            headless: selectedMode === "tiny" && headlessCheck.checked,
            tailscaleAuthKey: tsKeyField.text.trim(),
            cloudInit: cloudInitArea.text,
            portForwards: selectedRecipePorts
        }
        if (sourceKind === "iso") {
            params.iso = chosen
        } else {
            params.image = chosen
        }
        App.createVm(params)
    }

    contentItem: ScrollView {
        id: scroll
        clip: true
        contentWidth: availableWidth
        topPadding: 4

        ColumnLayout {
            x: 20
            width: scroll.availableWidth - 40
            spacing: 16

            Rectangle {
                Layout.fillWidth: true
                visible: dlg.sources.length === 0
                implicitHeight: noImageCol.implicitHeight + 24
                radius: 8
                color: Qt.alpha(Theme.accent, 0.08)
                border.width: 1
                border.color: Qt.alpha(Theme.accent, 0.28)

                ColumnLayout {
                    id: noImageCol
                    anchors.fill: parent
                    anchors.margins: 12
                    spacing: 8

                    RowLayout {
                        Layout.fillWidth: true
                        spacing: 10

                        ColumnLayout {
                            Layout.fillWidth: true
                            spacing: 2

                            Text {
                                Layout.fillWidth: true
                                text: App.pullActive
                                    ? ("Pulling " + (App.pullName || (dlg.sourceKind === "iso" ? "Omarchy ISO" : "Omarchy Cloud")) + "… " + Math.round(App.pullPercent) + "%")
                                    : (dlg.sourceKind === "iso"
                                        ? "No installer ISOs imported"
                                        : "No base image installed yet")
                                font.family: Theme.uiFont
                                font.pixelSize: 13
                                font.weight: Font.Medium
                                color: Theme.foreground
                                elide: Text.ElideRight
                            }

                            Text {
                                Layout.fillWidth: true
                                text: App.pullActive
                                    ? (App.pullBytesTotal > 0
                                        ? (App.formatBytes(App.pullBytesDone) + " / " + App.formatBytes(App.pullBytesTotal))
                                        : "Downloading image…")
                                    : (dlg.sourceKind === "iso"
                                        ? (App.baseTemplates.length > 0
                                            ? "Pull the Omarchy installer ISO or switch Source to Template."
                                            : "Pull the Omarchy installer ISO, or import one with omamox image import.")
                                        : "Pull the Omarchy Cloud base image (~2.4 GB) before launching a VM.")
                                font.family: Theme.uiFont
                                font.pixelSize: 12
                                color: Theme.muted
                                wrapMode: Text.WordWrap
                            }
                        }

                        OmButton {
                            visible: dlg.sourceKind === "iso" && !App.pullActive && App.baseTemplates.length > 0
                            text: "Use Template"
                            compact: true
                            onClicked: {
                                dlg.sourceKind = "base"
                                sourceCombo.currentIndex = 0
                            }
                        }

                        OmButton {
                            visible: !App.pullActive
                            text: dlg.sourceKind === "iso" ? "Pull Omarchy ISO" : "Pull Omarchy Cloud"
                            variant: "primary"
                            compact: true
                            onClicked: App.pullImage(dlg.sourceKind === "iso" ? "omarchy-iso" : "omarchy-cloud")
                        }
                    }

                    Rectangle {
                        Layout.fillWidth: true
                        visible: App.pullActive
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

            OmField {
                label: "Name"

                OmTextField {
                    id: nameField
                    Layout.fillWidth: true
                    placeholderText: dlg.disposableMode ? "Auto-generated (scratch-xxxx)" : "e.g. devbox-1"
                    onAccepted: dlg.accept()
                }
            }

            OmField {
                label: "Mode"
                hint: dlg.selectedMode === "tiny" ? "Hyprland only · ~400 MB" : "Full Quickshell desktop"

                OmSegmentedControl {
                    Layout.fillWidth: true
                    fill: true
                    model: [
                        { value: "tiny", label: "Tiny" },
                        { value: "full", label: "Full" }
                    ]
                    value: dlg.selectedMode
                    onActivated: function(mode) {
                        dlg.selectedMode = mode
                        if (mode === "full") {
                            headlessCheck.checked = false
                        }
                    }
                }
            }

            OmField {
                label: "Size"
                hint: dlg.presetSummary

                OmSegmentedControl {
                    Layout.fillWidth: true
                    fill: true
                    model: dlg.hasHostSizingDefault ? [
                        { value: "", label: "Default" },
                        { value: "nano", label: "Nano" },
                        { value: "small", label: "Small" },
                        { value: "medium", label: "Medium" },
                        { value: "large", label: "Large" }
                    ] : [
                        { value: "nano", label: "Nano" },
                        { value: "small", label: "Small" },
                        { value: "medium", label: "Medium" },
                        { value: "large", label: "Large" }
                    ]
                    value: dlg.selectedPreset
                    onActivated: function(preset) { dlg.selectedPreset = preset }
                }
            }

            OmDivider { Layout.fillWidth: true }

            // Collapsible Advanced section (Source, Recipes, Credentials, UEFI, Isolation, Tailscale, Cloud-init)
            Item {
                Layout.fillWidth: true
                implicitHeight: 20

                RowLayout {
                    anchors.fill: parent
                    spacing: 6

                    OmIcon {
                        name: dlg.advancedExpanded ? "chevron-down" : "chevron-right"
                        color: advancedMouse.containsMouse ? Theme.foreground : Theme.muted
                    }

                    Text {
                        text: "Advanced"
                        font.family: Theme.uiFont
                        font.pixelSize: 13
                        font.weight: Font.Medium
                        color: Theme.foreground
                    }

                    Text {
                        Layout.fillWidth: true
                        Layout.leftMargin: 4
                        text: "Image · Isolation · Cloud-init"
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        color: Theme.muted
                        elide: Text.ElideRight
                    }
                }

                MouseArea {
                    id: advancedMouse
                    anchors.fill: parent
                    hoverEnabled: true
                    cursorShape: Qt.PointingHandCursor
                    onClicked: dlg.advancedExpanded = !dlg.advancedExpanded
                }
            }

            ColumnLayout {
                Layout.fillWidth: true
                visible: dlg.advancedExpanded
                spacing: 14

                OmField {
                    label: "Source"

                    RowLayout {
                        Layout.fillWidth: true
                        spacing: 8

                        OmSegmentedControl {
                            implicitHeight: 32
                            model: [
                                { value: "base", label: "Template" },
                                { value: "iso", label: "ISO" }
                            ]
                            value: dlg.sourceKind
                            onActivated: function(kind) {
                                dlg.sourceKind = kind
                                sourceCombo.currentIndex = 0
                            }
                        }

                        OmComboBox {
                            id: sourceCombo
                            Layout.fillWidth: true
                            model: dlg.sources
                            textRole: "name"
                            placeholder: dlg.sourceKind === "iso" ? "No installer ISOs imported" : "No base templates imported"
                            detailFor: function(image) { return image.description || "" }
                        }
                    }
                }

                OmField {
                    visible: App.recipes.length > 0
                    label: "Recipes"

                    Flow {
                        Layout.fillWidth: true
                        spacing: 6

                        Repeater {
                            model: App.recipes
                            delegate: RecipeChip {
                                required property var modelData

                                text: modelData.title || modelData.name || ""
                                active: dlg.selectedRecipeName === modelData.name
                                onClicked: dlg.applyRecipe(modelData)

                                OmToolTip {
                                    visible: parent.hovered && text.length > 0
                                    text: modelData.description || ""
                                }
                            }
                        }
                    }
                }

                RowLayout {
                    Layout.fillWidth: true
                    spacing: 10

                    OmField {
                        Layout.fillWidth: false
                        Layout.preferredWidth: 160
                        label: "Username"

                        OmTextField {
                            id: userField
                            Layout.fillWidth: true
                            text: "omarchy"
                            placeholderText: "omarchy"
                            onAccepted: dlg.accept()
                        }
                    }

                    OmField {
                        label: "Password"

                        OmTextField {
                            id: passField
                            Layout.fillWidth: true
                            echoMode: TextInput.Password
                            placeholderText: "Passwordless SSH & sudo by default"
                            onAccepted: dlg.accept()
                        }
                    }
                }

                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 2

                    OmCheckBox {
                        id: uefiCheck
                        text: "UEFI firmware (OVMF)"
                        checked: true
                    }

                    OmCheckBox {
                        id: headlessCheck
                        text: "Headless (no virtual display / VNC)"
                        enabled: dlg.selectedMode === "tiny"
                    }

                    OmCheckBox {
                        id: isolateCheck
                        text: "Isolate guest network from host LAN and loopback"
                    }
                }

                OmField {
                    label: "Tailscale one-shot auth key"

                    OmTextField {
                        id: tsKeyField
                        Layout.fillWidth: true
                        echoMode: TextInput.Password
                        monospace: true
                        placeholderText: "tskey-auth-..."
                    }
                }

                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 2

                    OmCheckBox {
                        id: pureTsCheck
                        text: "Pure Tailscale SSH (disable sshd and host port forwarding)"
                    }

                    OmCheckBox {
                        id: noAcceptRoutesCheck
                        text: "Do not accept Tailscale subnet routes"
                    }
                }

                OmField {
                    label: "Cloud-init or setup script"
                    hint: "#cloud-config or #!/bin/bash"

                    OmTextArea {
                        id: cloudInitArea
                        Layout.fillWidth: true
                        minimumHeight: 110
                        placeholderText: "#!/bin/bash\nset -e\necho ready"
                    }
                }
            }

            Item { implicitHeight: 4 }
        }
    }

    actions: [
        OmButton {
            text: "Cancel"
            onClicked: dlg.reject()
        },
        OmButton {
            text: dlg.disposableMode ? "Launch Disposable VM" : "Launch VM"
            variant: "primary"
            enabled: dlg.hasSelectedSource
            tip: dlg.hasSelectedSource
                ? "Hold Alt to launch a disposable scratch VM"
                : "Pull a base image first before launching a VM"
            onClicked: dlg.accept()
        }
    ]
}
