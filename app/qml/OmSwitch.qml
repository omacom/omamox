import QtQuick
import QtQuick.Controls

AbstractButton {
    id: control

    checkable: true
    implicitWidth: 28
    implicitHeight: 16
    hoverEnabled: true
    opacity: enabled ? 1.0 : 0.4

    HoverHandler {
        cursorShape: control.enabled ? Qt.PointingHandCursor : Qt.ArrowCursor
    }

    background: Rectangle {
        radius: 8
        color: control.checked ? Theme.accent : Qt.alpha(Theme.foreground, 0.16)

        Behavior on color { ColorAnimation { duration: 120 } }

        Rectangle {
            visible: control.visualFocus
            anchors.fill: parent
            anchors.margins: -3
            radius: parent.radius + 3
            color: "transparent"
            border.width: 2
            border.color: Qt.alpha(Theme.accent, 0.55)
        }

        Rectangle {
            width: 12
            height: 12
            radius: 6
            y: 2
            x: control.checked ? parent.width - width - 2 : 2
            color: control.checked ? Theme.onAccent : (Theme.isLight ? Theme.background : Theme.foreground)

            Behavior on x { NumberAnimation { duration: 120; easing.type: Easing.OutCubic } }
            Behavior on color { ColorAnimation { duration: 120 } }
        }
    }
}
