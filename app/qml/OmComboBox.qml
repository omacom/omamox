import QtQuick
import QtQuick.Controls
import QtQuick.Layouts

// Themed ComboBox. The built-in `flat` drops the field chrome for use as an inline switcher.
// `detailFor` is an optional function(modelData) returning a muted trailing label for each option.
ComboBox {
    id: control

    property string placeholder: ""
    property var detailFor: null

    implicitHeight: flat ? 28 : 32
    font.family: Theme.uiFont
    font.pixelSize: 13
    hoverEnabled: true
    opacity: enabled ? 1.0 : 0.45

    contentItem: Text {
        leftPadding: control.flat ? 6 : 10
        topPadding: 0
        bottomPadding: 0
        text: control.count > 0 ? control.displayText : control.placeholder
        font.family: control.font.family
        font.pixelSize: control.font.pixelSize
        font.weight: control.flat ? Font.DemiBold : Font.Normal
        color: control.count > 0 ? Theme.foreground : Theme.muted
        verticalAlignment: Text.AlignVCenter
        elide: Text.ElideRight
    }

    indicator: OmIcon {
        x: control.width - width - (control.flat ? 4 : 8)
        y: (control.height - height) / 2
        visible: control.count > 0
        name: "chevron-down"
    }

    background: Rectangle {
        radius: 6
        color: Qt.alpha(Theme.foreground, control.flat ? ((control.enabled && control.count > 0 && (control.hovered || control.popup.visible)) ? 0.07 : 0) : 0.04)
        border.width: control.flat ? 0 : 1
        border.color: control.enabled && control.count > 0 && (control.visualFocus || control.popup.visible) ? Theme.accent
                    : (control.enabled && control.count > 0 && control.hovered ? Theme.borderStrong : Theme.border)

        Behavior on color { ColorAnimation { duration: 100 } }
        Behavior on border.color { ColorAnimation { duration: 100 } }
    }

    popup: Popup {
        y: control.height + 4
        width: Math.max(control.width, 200)
        focus: true
        padding: 5
        topInset: 0
        bottomInset: 0
        leftInset: 0
        rightInset: 0
        margins: 8
        onAboutToShow: if (control.count === 0) close()

        background: OmSurface {}

        contentItem: ListView {
            clip: true
            implicitHeight: Math.min(240, control.count * 30)
            model: control.delegateModel
            currentIndex: control.highlightedIndex
            highlightMoveDuration: 0
        }
    }

    delegate: ItemDelegate {
        id: option

        required property var modelData
        required property int index

        width: ListView.view ? ListView.view.width : control.width
        implicitHeight: 30
        height: 30
        padding: 0
        topPadding: 0
        bottomPadding: 0
        leftPadding: 10
        rightPadding: 10
        topInset: 0
        bottomInset: 0
        leftInset: 0
        rightInset: 0
        highlighted: control.highlightedIndex === index

        contentItem: RowLayout {
            spacing: 10

            Text {
                Layout.fillWidth: true
                Layout.alignment: Qt.AlignVCenter
                text: option.modelData[control.textRole] || ""
                font.family: Theme.uiFont
                font.pixelSize: 13
                color: Theme.foreground
                verticalAlignment: Text.AlignVCenter
                elide: Text.ElideRight
            }

            Text {
                Layout.maximumWidth: option.width * 0.6
                Layout.alignment: Qt.AlignVCenter
                visible: text.length > 0
                text: control.detailFor ? control.detailFor(option.modelData) : ""
                font.family: Theme.uiFont
                font.pixelSize: 12
                color: Theme.muted
                verticalAlignment: Text.AlignVCenter
                elide: Text.ElideRight
            }

            OmIcon {
                Layout.alignment: Qt.AlignVCenter
                opacity: control.currentIndex === option.index ? 1 : 0
                name: "check"
                color: Theme.accent
            }
        }

        background: Rectangle {
            radius: 5
            color: Qt.alpha(Theme.foreground, option.highlighted ? 0.08 : 0)
        }
    }
}
