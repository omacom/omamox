import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

MenuItem {
    id: item

    property bool destructive: false
    property string shortcut: ""

    implicitHeight: 30
    height: visible ? implicitHeight : 0
    topPadding: 0
    bottomPadding: 0
    leftPadding: 10
    rightPadding: 10
    topInset: 0
    bottomInset: 0
    leftInset: 0
    rightInset: 0
    font.family: Theme.uiFont
    font.pixelSize: 13
    indicator: null
    arrow: null

    contentItem: RowLayout {
        spacing: 12

        Text {
            Layout.fillWidth: true
            Layout.alignment: Qt.AlignVCenter
            text: item.text
            font: item.font
            color: !item.enabled ? Qt.alpha(Theme.foreground, 0.32)
                 : (item.destructive ? Theme.red : Theme.foreground)
            verticalAlignment: Text.AlignVCenter
            elide: Text.ElideRight
        }

        Text {
            Layout.alignment: Qt.AlignVCenter
            visible: item.shortcut.length > 0
            text: item.shortcut
            font.family: Theme.monoFont
            font.pixelSize: 11
            color: Qt.alpha(Theme.foreground, item.enabled ? 0.42 : 0.22)
            verticalAlignment: Text.AlignVCenter
        }
    }

    background: Rectangle {
        radius: 5
        color: Qt.alpha(item.destructive ? Theme.red : Theme.foreground, item.highlighted ? 0.10 : 0)
    }
}
