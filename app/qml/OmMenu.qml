import QtQuick
import QtQuick.Controls

Menu {
    padding: 5
    margins: 8

    background: OmSurface { implicitWidth: 236 }

    enter: Transition {
        NumberAnimation { property: "opacity"; from: 0; to: 1; duration: 90 }
    }
    exit: Transition {
        NumberAnimation { property: "opacity"; from: 1; to: 0; duration: 70 }
    }
}
