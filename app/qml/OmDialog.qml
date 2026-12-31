import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

// Modal dialog chrome: dimmed backdrop, elevated surface, title and description, right-aligned actions.
// Have the confirming action call accept() and do the work in onAccepted.
Dialog {
    id: dlg

    property string description: ""
    property bool headerDivider: false
    property bool footerDivider: false
    property Item initialFocusItem: null
    property alias actions: actionRow.data

    modal: true
    focus: true
    anchors.centerIn: parent
    horizontalPadding: 20
    verticalPadding: 4
    closePolicy: Popup.CloseOnEscape | Popup.CloseOnPressOutside

    onOpened: {
        if (initialFocusItem) {
            initialFocusItem.forceActiveFocus()
        }
    }

    Overlay.modal: Rectangle {
        color: Qt.rgba(0, 0, 0, Theme.isLight ? 0.25 : 0.5)

        Behavior on opacity { NumberAnimation { duration: 120 } }
    }

    enter: Transition {
        NumberAnimation { property: "opacity"; from: 0; to: 1; duration: 120; easing.type: Easing.OutCubic }
        NumberAnimation { property: "scale"; from: 0.97; to: 1; duration: 120; easing.type: Easing.OutCubic }
    }
    exit: Transition {
        NumberAnimation { property: "opacity"; from: 1; to: 0; duration: 80 }
    }

    background: OmSurface {
        cornerRadius: 12
        fill: Theme.surface
    }

    header: ColumnLayout {
        spacing: 6

        Text {
            Layout.fillWidth: true
            Layout.topMargin: 18
            Layout.leftMargin: 20
            Layout.rightMargin: 20
            text: dlg.title
            font.family: Theme.uiFont
            font.pixelSize: 15
            font.weight: Font.DemiBold
            color: Theme.foreground
            elide: Text.ElideRight
        }

        Text {
            Layout.fillWidth: true
            Layout.leftMargin: 20
            Layout.rightMargin: 20
            visible: dlg.description.length > 0
            text: dlg.description
            font.family: Theme.uiFont
            font.pixelSize: 13
            lineHeight: 1.25
            color: Theme.muted
            wrapMode: Text.WordWrap
        }

        Item { implicitHeight: 5 }

        OmDivider {
            Layout.fillWidth: true
            Layout.leftMargin: 1
            Layout.rightMargin: 1
            opacity: dlg.headerDivider ? 1 : 0
        }
    }

    footer: Item {
        implicitHeight: 62

        OmDivider {
            visible: dlg.footerDivider
            anchors.left: parent.left
            anchors.right: parent.right
            anchors.leftMargin: 1
            anchors.rightMargin: 1
        }

        RowLayout {
            id: actionRow
            anchors.right: parent.right
            anchors.rightMargin: 20
            anchors.verticalCenter: parent.verticalCenter
            spacing: 8
        }
    }
}
