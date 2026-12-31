import QtQuick
import QtQuick.Layouts

// Omarchy block-letter shimmer + bouncing scanner beam matching the terminal boot animation.
ColumnLayout {
    id: splash

    property bool active: false
    property bool errorState: false
    property string label: "Connecting to screen"
    property real maxWidth: 680

    property int frame: 0
    property double startedAt: 0
    property string elapsedText: "0.0s"

    readonly property var fullLogo: [
        "                 ▄▄▄                                                             ",
        " ▄█████▄    ▄███████████▄    ▄███████   ▄███████   ▄███████   ▄█   █▄    ▄█   █▄ ",
        "███   ███  ███   ███   ███  ███   ███  ███   ███  ███   ███  ███   ███  ███   ███",
        "███   ███  ███   ███   ███  ███   ███  ███   ███  ███   █▀   ███   ███  ███   ███",
        "███   ███  ███   ███   ███ ▄███▄▄▄███ ▄███▄▄▄██▀  ███       ▄███▄▄▄███▄ ███▄▄▄███",
        "███   ███  ███   ███   ███ ▀███▀▀▀███ ▀███▀▀▀▀    ███      ▀▀███▀▀▀███  ▀▀▀▀▀▀███",
        "███   ███  ███   ███   ███  ███   ███ ██████████  ███   █▄   ███   ███  ▄██   ███",
        "███   ███  ███   ███   ███  ███   ███  ███   ███  ███   ███  ███   ███  ███   ███",
        " ▀█████▀    ▀█   ███   █▀   ███   █▀   ███   ███  ███████▀   ███   █▀    ▀█████▀ ",
        "                                       ███   █▀                                  "
    ]
    readonly property var spinnerFrames: ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"]
    readonly property int logoCols: 81
    readonly property int logoRows: 10
    readonly property real cellW: Math.max(4, Math.min(8, Math.floor(Math.max(324, maxWidth) / logoCols)))
    readonly property real cellH: cellW * 2

    spacing: 20

    onActiveChanged: {
        if (active) {
            frame = 0
            startedAt = Date.now()
            elapsedText = "0.0s"
        }
        logoCanvas.requestPaint()
        beamCanvas.requestPaint()
    }

    onErrorStateChanged: {
        logoCanvas.requestPaint()
        beamCanvas.requestPaint()
    }

    Connections {
        target: Theme
        function onThemeChanged() {
            logoCanvas.requestPaint()
            beamCanvas.requestPaint()
        }
    }

    Timer {
        interval: 65
        repeat: true
        running: splash.active && splash.visible
        onTriggered: {
            splash.frame += 1
            var secs = Math.max(0, (Date.now() - splash.startedAt) / 1000.0)
            splash.elapsedText = secs.toFixed(1) + "s"
            logoCanvas.requestPaint()
            beamCanvas.requestPaint()
        }
    }

    Canvas {
        id: logoCanvas
        Layout.alignment: Qt.AlignHCenter
        implicitWidth: splash.logoCols * splash.cellW
        implicitHeight: splash.logoRows * splash.cellH
        onWidthChanged: requestPaint()
        onHeightChanged: requestPaint()

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)

            var cw = splash.cellW
            var ch = splash.cellH
            var gapX = cw >= 6 ? 1 : 0.5
            var gapY = cw >= 6 ? 1 : 0.5
            var baseColor = splash.errorState
                ? Qt.alpha(Theme.red, 0.38)
                : Qt.alpha(Theme.foreground, Theme.isLight ? 0.42 : 0.35)
            var midColor = Qt.alpha(Theme.cyan, 0.72)
            var hiColor = Theme.cyan
            var coreColor = Theme.foreground

            var waveSpan = splash.logoCols + 28
            var wavePos = (splash.frame * 2) % waveSpan

            for (var r = 0; r < splash.logoRows; ++r) {
                var line = splash.fullLogo[r]
                var y = r * ch
                for (var c = 0; c < line.length; ++c) {
                    var chRune = line.charAt(c)
                    if (chRune === " ") continue

                    var fill = baseColor
                    if (splash.active) {
                        var d = Math.abs((c + r * 2) - (wavePos - 10))
                        if (d <= 2) fill = coreColor
                        else if (d <= 6) fill = hiColor
                        else if (d <= 11) fill = midColor
                    }
                    ctx.fillStyle = fill

                    var x = c * cw
                    var rw = Math.max(1, cw - gapX)
                    if (chRune === "█") {
                        ctx.fillRect(x, y, rw, Math.max(1, ch - gapY))
                    } else if (chRune === "▄") {
                        ctx.fillRect(x, y + ch * 0.5, rw, Math.max(1, ch * 0.5 - gapY))
                    } else if (chRune === "▀") {
                        ctx.fillRect(x, y, rw, Math.max(1, ch * 0.5 - gapY * 0.5))
                    }
                }
            }
        }
    }

    Canvas {
        id: beamCanvas
        Layout.alignment: Qt.AlignHCenter
        visible: splash.active || splash.errorState
        implicitWidth: Math.min(360, logoCanvas.implicitWidth * 0.62)
        implicitHeight: 14
        onWidthChanged: requestPaint()

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)

            var slots = 44
            var sw = width / slots
            var cy = height * 0.5

            if (splash.errorState) {
                ctx.fillStyle = Qt.alpha(Theme.red, 0.55)
                ctx.fillRect(0, cy - 1, width, 2)
                return
            }

            var period = 2 * (slots - 1)
            var pos = splash.frame % period
            if (pos >= slots) pos = period - pos

            for (var i = 0; i < slots; ++i) {
                var d = Math.abs(i - pos)
                var x = i * sw
                if (d === 0) {
                    ctx.fillStyle = Theme.foreground
                    ctx.fillRect(x, 1, Math.max(2, sw - 0.5), height - 2)
                } else if (d === 1) {
                    ctx.fillStyle = Theme.cyan
                    ctx.fillRect(x, 1, Math.max(2, sw - 0.5), height - 2)
                } else if (d === 2) {
                    ctx.fillStyle = Qt.alpha(Theme.cyan, 0.65)
                    ctx.fillRect(x, 1.5, Math.max(2, sw - 0.5), height - 3)
                } else if (d === 3) {
                    ctx.fillStyle = Qt.alpha(Theme.cyan, 0.30)
                    ctx.fillRect(x, 2, Math.max(2, sw - 0.5), height - 4)
                } else {
                    ctx.fillStyle = Qt.alpha(Theme.foreground, Theme.isLight ? 0.28 : 0.22)
                    ctx.fillRect(x, cy - 0.5, sw, 1)
                }
            }
        }
    }

    RowLayout {
        Layout.alignment: Qt.AlignHCenter
        visible: splash.active
        spacing: 10

        Text {
            text: splash.spinnerFrames[splash.frame % splash.spinnerFrames.length]
            font.family: Theme.monoFont
            font.pixelSize: 13
            color: Theme.cyan
        }

        Text {
            text: splash.label
            font.family: Theme.monoFont
            font.pixelSize: 13
            color: Theme.foreground
        }

        Text {
            text: splash.elapsedText
            font.family: Theme.monoFont
            font.pixelSize: 13
            color: Theme.muted
        }
    }
}
