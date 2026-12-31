import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

Rectangle {
    id: drawer

    property string vmName: ""
    property var expandedThinkingIds: ({})
    signal closeRequested()

    readonly property string displayVmName: vmName.length > 0 ? vmName : (AgentChat.activeVmName || "VM")
    readonly property bool busyOnOtherVm: AgentChat.busy && AgentChat.busyVmName.length > 0 && AgentChat.busyVmName !== displayVmName
    readonly property string footerStatusText: busyOnOtherVm
        ? ("Running on " + AgentChat.busyVmName + "…")
        : AgentChat.statusText
    readonly property var markdownStyle: ({
        uiFont: Theme.uiFont,
        monoFont: Theme.monoFont,
        fontPixelSize: 13,
        foreground: Theme.foreground,
        muted: Theme.muted,
        accent: Theme.accent,
        border: Theme.border,
        codeBg: Qt.alpha(Theme.foreground, Theme.isLight ? 0.08 : 0.10),
        codeBlockBg: Theme.background,
        tableHeaderBg: Qt.alpha(Theme.foreground, Theme.isLight ? 0.06 : 0.07)
    })

    onVmNameChanged: expandedThinkingIds = ({})

    function toggleThinking(msgId) {
        var next = Object.assign({}, expandedThinkingIds)
        next[msgId] = !next[msgId]
        expandedThinkingIds = next
    }

    readonly property var starterPrompts: [
        {
            label: "Check system & logs",
            prompt: "Check system health, disk and memory usage, and any recent failed systemd units or journal errors on this VM."
        },
        {
            label: "Screenshot & inspect screen",
            prompt: "Take a screenshot of this VM and describe what is currently visible on screen."
        },
        {
            label: "Snapshot before changes",
            prompt: "Create a safety snapshot of this VM before we make any changes, and confirm once it is saved."
        }
    ]

    color: Theme.surface

    function focusInput() {
        composerInput.forceActiveFocus()
    }

    function submit() {
        var text = composerInput.text.trim()
        if (text.length === 0 || AgentChat.busy) return
        composerInput.text = ""
        AgentChat.sendMessage(text)
    }

    function indexForId(list, id) {
        if (!list) return -1
        for (var i = 0; i < list.length; ++i) {
            if (list[i].id === id) return i
        }
        return list.length > 0 ? 0 : -1
    }

    function activityLabel(act) {
        var label = (act && act.label) ? String(act.label) : ""
        if (!act || act.state !== "done" || label.length === 0) return label
        var sp = label.indexOf(" ")
        if (sp <= 0) return label
        var past = ({
            "Running": "Ran",
            "Capturing": "Captured",
            "Reading": "Read",
            "Writing": "Wrote",
            "Editing": "Edited",
            "Creating": "Created",
            "Restoring": "Restored",
            "Clicking": "Clicked",
            "Scrolling": "Scrolled",
            "Typing": "Typed",
            "Sending": "Sent",
            "Waiting": "Waited",
            "Checking": "Checked",
            "Starting": "Started",
            "Stopping": "Stopped",
            "Listing": "Listed"
        })[label.slice(0, sp)]
        return past ? (past + label.slice(sp)) : label
    }

    OmDivider {
        anchors.left: parent.left
        anchors.top: parent.top
        anchors.bottom: parent.bottom
        width: 1
    }

    ColumnLayout {
        anchors.fill: parent
        anchors.leftMargin: 1
        spacing: 0

        // Top bar: Agent selector, Model selector, Clear, Close
        Item {
            Layout.fillWidth: true
            implicitHeight: 40

            RowLayout {
                anchors.fill: parent
                anchors.leftMargin: 8
                anchors.rightMargin: 8
                spacing: 4

                OmComboBox {
                    id: agentCombo
                    Layout.preferredWidth: 116
                    flat: true
                    font.pixelSize: 12
                    enabled: !AgentChat.busy && AgentChat.agents.length > 0
                    model: AgentChat.agents
                    textRole: "label"
                    placeholder: "No agent"
                    currentIndex: drawer.indexForId(AgentChat.agents, AgentChat.selectedAgent)
                    onActivated: function(idx) {
                        if (idx >= 0 && idx < AgentChat.agents.length) {
                            AgentChat.selectAgent(AgentChat.agents[idx].id)
                        }
                    }
                }

                OmComboBox {
                    id: modelCombo
                    objectName: "agentModelCombo"
                    Layout.fillWidth: true
                    flat: true
                    font.pixelSize: 12
                    enabled: AgentChat.models.length > 0
                    model: AgentChat.models
                    textRole: "label"
                    placeholder: "Default"
                    currentIndex: drawer.indexForId(AgentChat.models, AgentChat.selectedModel)
                    onActivated: function(idx) {
                        if (idx >= 0 && idx < AgentChat.models.length) {
                            AgentChat.selectModel(AgentChat.models[idx].id)
                        }
                    }
                }

                OmButton {
                    text: "Clear"
                    variant: "ghost"
                    muted: true
                    compact: true
                    enabled: AgentChat.messages.length > 0 && (!AgentChat.busy || drawer.busyOnOtherVm)
                    tip: "Clear conversation"
                    onClicked: {
                        drawer.expandedThinkingIds = ({})
                        AgentChat.clearSession()
                    }
                }

                OmButton {
                    glyph: "close"
                    variant: "ghost"
                    muted: true
                    compact: true
                    tip: "Close Agent (Ctrl+Shift+A)"
                    onClicked: drawer.closeRequested()
                }
            }

            OmDivider {
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.bottom: parent.bottom
            }
        }

        // Conversation area or Empty state
        Item {
            Layout.fillWidth: true
            Layout.fillHeight: true

            // Empty State
            ColumnLayout {
                anchors.verticalCenter: parent.verticalCenter
                anchors.left: parent.left
                anchors.right: parent.right
                anchors.margins: 20
                spacing: 14
                visible: AgentChat.messages.length === 0

                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 6

                    RowLayout {
                        spacing: 7

                        OmIcon {
                            name: "sparkle"
                            size: 16
                            color: Theme.accent
                        }

                        Text {
                            Layout.fillWidth: true
                            text: "Drive " + drawer.displayVmName + " with an agent"
                            font.family: Theme.uiFont
                            font.pixelSize: 14
                            font.weight: Font.DemiBold
                            color: Theme.foreground
                            elide: Text.ElideRight
                        }
                    }

                    Text {
                        Layout.fillWidth: true
                        text: AgentChat.agents.length > 0
                            ? "Run commands, capture screenshots, click the UI, or manage snapshots on this VM."
                            : "No Omarchy coding agents detected. Install Claude Code, Codex, Antigravity, OpenCode, or Pi."
                        wrapMode: Text.WordWrap
                        font.family: Theme.uiFont
                        font.pixelSize: 12
                        lineHeight: 1.3
                        color: Theme.muted
                    }
                }

                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 6
                    visible: AgentChat.agents.length > 0

                    Repeater {
                        model: drawer.starterPrompts
                        delegate: Rectangle {
                            id: chip
                            required property var modelData

                            Layout.fillWidth: true
                            implicitHeight: 36
                            radius: 7
                            color: Qt.alpha(Theme.foreground, chipMouse.containsMouse ? 0.08 : 0.04)
                            border.width: 1
                            border.color: chipMouse.containsMouse ? Theme.borderStrong : Theme.border

                            Behavior on color { ColorAnimation { duration: 100 } }
                            Behavior on border.color { ColorAnimation { duration: 100 } }

                            MouseArea {
                                id: chipMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                cursorShape: Qt.PointingHandCursor
                                onClicked: AgentChat.sendMessage(chip.modelData.prompt)
                            }

                            RowLayout {
                                anchors.fill: parent
                                anchors.leftMargin: 12
                                anchors.rightMargin: 10
                                spacing: 8

                                Text {
                                    Layout.fillWidth: true
                                    text: chip.modelData.label
                                    font.family: Theme.uiFont
                                    font.pixelSize: 12
                                    font.weight: Font.Medium
                                    color: Theme.foreground
                                    elide: Text.ElideRight
                                }

                                OmIcon {
                                    name: "chevron-right"
                                    size: 14
                                    color: chipMouse.containsMouse ? Theme.foreground : Theme.muted
                                }
                            }
                        }
                    }
                }
            }

            // Message List
            ListView {
                id: msgList
                anchors.fill: parent
                visible: AgentChat.messages.length > 0
                clip: true
                spacing: 14
                topMargin: 14
                bottomMargin: 14
                leftMargin: 14
                rightMargin: 14
                model: AgentChat.messages

                ScrollBar.vertical: ScrollBar {
                    policy: ScrollBar.AsNeeded
                }

                onCountChanged: Qt.callLater(msgList.positionViewAtEnd)
                onContentHeightChanged: {
                    if (AgentChat.busy || atYEnd) {
                        Qt.callLater(msgList.positionViewAtEnd)
                    }
                }

                delegate: Item {
                    id: msgDelegate
                    required property var modelData
                    readonly property string role: modelData.role || "assistant"
                    readonly property string bodyText: modelData.text || ""
                    readonly property string thinkingText: modelData.thinking || ""
                    readonly property var activities: modelData.activities || []
                    readonly property bool isStreaming: modelData.streaming === true
                    readonly property bool thinkingExpanded: drawer.expandedThinkingIds[modelData.id] === true

                    width: msgList.width - msgList.leftMargin - msgList.rightMargin
                    implicitHeight: msgCol.implicitHeight

                    ColumnLayout {
                        id: msgCol
                        width: parent.width
                        spacing: 8

                        // User prompt card
                        Rectangle {
                            visible: msgDelegate.role === "user"
                            Layout.fillWidth: true
                            implicitHeight: userEdit.implicitHeight + 20
                            radius: 8
                            color: Qt.alpha(Theme.accent, Theme.isLight ? 0.11 : 0.14)
                            border.width: 1
                            border.color: Qt.alpha(Theme.accent, Theme.isLight ? 0.28 : 0.24)

                            TextEdit {
                                id: userEdit
                                anchors.left: parent.left
                                anchors.right: parent.right
                                anchors.top: parent.top
                                anchors.margins: 10
                                readOnly: true
                                selectByMouse: true
                                wrapMode: TextEdit.Wrap
                                text: msgDelegate.bodyText
                                font.family: Theme.uiFont
                                font.pixelSize: 13
                                color: Theme.foreground
                                selectionColor: Qt.alpha(Theme.accent, 0.35)
                                selectedTextColor: Theme.foreground
                            }
                        }

                        // Error card
                        Rectangle {
                            visible: msgDelegate.role === "error"
                            Layout.fillWidth: true
                            implicitHeight: errRow.implicitHeight + 20
                            radius: 8
                            color: Qt.alpha(Theme.red, 0.10)
                            border.width: 1
                            border.color: Qt.alpha(Theme.red, 0.30)

                            RowLayout {
                                id: errRow
                                anchors.left: parent.left
                                anchors.right: parent.right
                                anchors.top: parent.top
                                anchors.margins: 10
                                spacing: 8

                                OmDot {
                                    Layout.alignment: Qt.AlignTop
                                    Layout.topMargin: 5
                                    tone: Theme.red
                                }

                                TextEdit {
                                    Layout.fillWidth: true
                                    readOnly: true
                                    selectByMouse: true
                                    wrapMode: TextEdit.Wrap
                                    text: msgDelegate.bodyText
                                    font.family: Theme.uiFont
                                    font.pixelSize: 12
                                    color: Theme.foreground
                                    selectionColor: Qt.alpha(Theme.accent, 0.35)
                                    selectedTextColor: Theme.foreground
                                }
                            }
                        }

                        // Assistant collapsible thinking
                        ColumnLayout {
                            visible: msgDelegate.role === "assistant" && msgDelegate.thinkingText.length > 0
                            Layout.fillWidth: true
                            spacing: 4

                            RowLayout {
                                spacing: 4

                                MouseArea {
                                    Layout.preferredWidth: thinkToggleRow.implicitWidth
                                    Layout.preferredHeight: 20
                                    cursorShape: Qt.PointingHandCursor
                                    onClicked: drawer.toggleThinking(msgDelegate.modelData.id)

                                    RowLayout {
                                        id: thinkToggleRow
                                        anchors.verticalCenter: parent.verticalCenter
                                        spacing: 4

                                        OmIcon {
                                            name: msgDelegate.thinkingExpanded ? "chevron-down" : "chevron-right"
                                            size: 12
                                            color: Theme.muted
                                        }

                                        Text {
                                            text: "Thinking"
                                            font.family: Theme.uiFont
                                            font.pixelSize: 11
                                            font.weight: Font.Medium
                                            color: Theme.muted
                                        }
                                    }
                                }
                            }

                            RowLayout {
                                visible: msgDelegate.thinkingExpanded
                                Layout.fillWidth: true
                                spacing: 8

                                Rectangle {
                                    Layout.preferredWidth: 2
                                    Layout.fillHeight: true
                                    radius: 1
                                    color: Theme.borderStrong
                                }

                                TextEdit {
                                    Layout.fillWidth: true
                                    readOnly: true
                                    selectByMouse: true
                                    wrapMode: TextEdit.Wrap
                                    text: msgDelegate.thinkingText
                                    font.family: Theme.uiFont
                                    font.pixelSize: 12
                                    color: Theme.muted
                                    selectionColor: Qt.alpha(Theme.accent, 0.35)
                                    selectedTextColor: Theme.foreground
                                }
                            }
                        }

                        // Tool-call activity pills
                        Flow {
                            visible: msgDelegate.role === "assistant" && msgDelegate.activities.length > 0
                            Layout.fillWidth: true
                            spacing: 6

                            Repeater {
                                model: msgDelegate.activities
                                delegate: Rectangle {
                                    id: pill
                                    required property var modelData
                                    readonly property string actState: modelData.state || "running"

                                    implicitWidth: Math.min(msgDelegate.width, pillRow.implicitWidth + 16)
                                    implicitHeight: 23
                                    radius: 11
                                    color: Qt.alpha(Theme.foreground, Theme.isLight ? 0.045 : 0.055)
                                    border.width: 1
                                    border.color: actState === "error"
                                        ? Qt.alpha(Theme.red, 0.35)
                                        : (actState === "running" ? Qt.alpha(Theme.accent, 0.35) : Theme.border)

                                    RowLayout {
                                        id: pillRow
                                        anchors.verticalCenter: parent.verticalCenter
                                        anchors.left: parent.left
                                        anchors.leftMargin: 8
                                        anchors.right: parent.right
                                        anchors.rightMargin: 8
                                        spacing: 6

                                        OmDot {
                                            implicitWidth: 6
                                            implicitHeight: 6
                                            tone: pill.actState === "error"
                                                ? Theme.red
                                                : (pill.actState === "done" ? Theme.green : Theme.accent)

                                            SequentialAnimation on opacity {
                                                running: pill.actState === "running"
                                                loops: Animation.Infinite
                                                NumberAnimation { from: 1.0; to: 0.25; duration: 550; easing.type: Easing.InOutSine }
                                                NumberAnimation { from: 0.25; to: 1.0; duration: 550; easing.type: Easing.InOutSine }
                                            }
                                        }

                                        Text {
                                            Layout.fillWidth: true
                                            text: drawer.activityLabel(pill.modelData)
                                            font.family: Theme.monoFont
                                            font.pixelSize: 11
                                            color: Theme.foreground
                                            elide: Text.ElideRight
                                        }
                                    }
                                }
                            }
                        }

                        // Pending streaming placeholder
                        RowLayout {
                            visible: msgDelegate.role === "assistant" && msgDelegate.isStreaming &&
                                     msgDelegate.bodyText.length === 0 && msgDelegate.activities.length === 0
                            spacing: 7

                            OmDot {
                                tone: Theme.accent
                                SequentialAnimation on opacity {
                                    running: msgDelegate.isStreaming
                                    loops: Animation.Infinite
                                    NumberAnimation { from: 1.0; to: 0.25; duration: 600; easing.type: Easing.InOutSine }
                                    NumberAnimation { from: 0.25; to: 1.0; duration: 600; easing.type: Easing.InOutSine }
                                }
                            }

                            Text {
                                text: AgentChat.statusText.length > 0 ? AgentChat.statusText : "Thinking…"
                                font.family: Theme.uiFont
                                font.pixelSize: 12
                                color: Theme.muted
                            }
                        }

                        // Assistant response text (Markdown)
                        TextEdit {
                            id: bodyEdit
                            objectName: msgDelegate.role === "assistant" ? "agentMarkdownBody" : ""
                            visible: msgDelegate.role === "assistant" && msgDelegate.bodyText.length > 0
                            Layout.fillWidth: true
                            readOnly: true
                            selectByMouse: true
                            textFormat: TextEdit.RichText
                            wrapMode: TextEdit.Wrap
                            font.family: Theme.uiFont
                            font.pixelSize: 13
                            color: Theme.foreground
                            selectionColor: Qt.alpha(Theme.accent, 0.35)
                            selectedTextColor: Theme.foreground
                            onLinkActivated: function(link) { Qt.openUrlExternally(link) }

                            HoverHandler {
                                cursorShape: bodyEdit.hoveredLink.length > 0 ? Qt.PointingHandCursor : Qt.IBeamCursor
                            }

                            function syncMarkdown() {
                                if (msgDelegate.role !== "assistant" || msgDelegate.bodyText.length === 0) return
                                AgentChat.renderMarkdown(bodyEdit.textDocument, msgDelegate.bodyText, drawer.markdownStyle)
                            }

                            Component.onCompleted: syncMarkdown()
                            Connections {
                                target: msgDelegate
                                function onBodyTextChanged() { bodyEdit.syncMarkdown() }
                            }
                            Connections {
                                target: drawer
                                function onMarkdownStyleChanged() { bodyEdit.syncMarkdown() }
                            }
                        }
                    }
                }
            }
        }

        OmDivider { Layout.fillWidth: true }

        // Bottom Composer
        ColumnLayout {
            Layout.fillWidth: true
            Layout.margins: 10
            spacing: 6

            RowLayout {
                visible: AgentChat.busy && drawer.footerStatusText.length > 0
                Layout.fillWidth: true
                Layout.leftMargin: 2
                spacing: 6

                OmDot {
                    tone: Theme.accent
                    SequentialAnimation on opacity {
                        running: AgentChat.busy
                        loops: Animation.Infinite
                        NumberAnimation { from: 1.0; to: 0.25; duration: 550; easing.type: Easing.InOutSine }
                        NumberAnimation { from: 0.25; to: 1.0; duration: 550; easing.type: Easing.InOutSine }
                    }
                }

                Text {
                    Layout.fillWidth: true
                    text: drawer.footerStatusText
                    font.family: Theme.monoFont
                    font.pixelSize: 11
                    color: Theme.muted
                    elide: Text.ElideRight
                }
            }

            Rectangle {
                Layout.fillWidth: true
                implicitHeight: composerCol.implicitHeight + 12
                radius: 8
                color: Theme.background
                border.width: 1
                border.color: composerInput.activeFocus ? Theme.accent : Theme.border

                Behavior on border.color { ColorAnimation { duration: 100 } }

                ColumnLayout {
                    id: composerCol
                    anchors.left: parent.left
                    anchors.right: parent.right
                    anchors.top: parent.top
                    anchors.margins: 6
                    spacing: 4

                    Flickable {
                        id: composerFlick
                        Layout.fillWidth: true
                        implicitHeight: Math.min(112, Math.max(40, composerInput.contentHeight + 12))
                        contentWidth: width
                        contentHeight: composerInput.contentHeight + 12
                        clip: true

                        TextArea.flickable: TextArea {
                            id: composerInput
                            padding: 6
                            font.family: Theme.uiFont
                            font.pixelSize: 13
                            color: Theme.foreground
                            placeholderTextColor: Theme.muted
                            placeholderText: "Ask agent to drive " + drawer.displayVmName + "…"
                            selectionColor: Qt.alpha(Theme.accent, 0.35)
                            selectedTextColor: Theme.foreground
                            selectByMouse: true
                            wrapMode: TextEdit.Wrap
                            background: null

                            Keys.onPressed: function(event) {
                                if (event.key === Qt.Key_Return || event.key === Qt.Key_Enter) {
                                    if (!(event.modifiers & Qt.ShiftModifier)) {
                                        event.accepted = true
                                        drawer.submit()
                                    }
                                }
                            }
                        }
                    }

                    RowLayout {
                        Layout.fillWidth: true
                        Layout.leftMargin: 6
                        Layout.rightMargin: 2
                        spacing: 8

                        Text {
                            Layout.fillWidth: true
                            text: "Enter to send · Shift+Enter newline"
                            font.family: Theme.uiFont
                            font.pixelSize: 11
                            color: Theme.muted
                            elide: Text.ElideRight
                        }

                        OmButton {
                            visible: !AgentChat.busy
                            glyph: "send"
                            variant: "primary"
                            compact: true
                            enabled: composerInput.text.trim().length > 0 && AgentChat.agents.length > 0
                            tip: "Send message"
                            onClicked: drawer.submit()
                        }

                        OmButton {
                            visible: AgentChat.busy
                            glyph: "stop"
                            text: "Stop"
                            destructive: true
                            compact: true
                            tip: drawer.busyOnOtherVm ? ("Stop agent on " + AgentChat.busyVmName) : "Stop agent"
                            onClicked: AgentChat.stop()
                        }
                    }
                }
            }
        }
    }
}
