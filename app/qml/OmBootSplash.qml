import QtQuick
import QtQuick.Layouts

// Omarchy graphical display signal-lock splash: same pixel-block family as the
// terminal boot animation, reimagined as a vertical raster scan inside a crisp
// viewfinder bezel with a symmetric sync-wave bar underneath.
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
    readonly property real cellW: Math.max(4, Math.min(7, Math.floor(Math.max(324, maxWidth - 56) / logoCols)))
    readonly property real cellH: cellW * 2

    spacing: 18

    onActiveChanged: {
        if (active) {
            frame = 0
            startedAt = Date.now()
            elapsedText = "0.0s"
        }
        screenCanvas.requestPaint()
        waveCanvas.requestPaint()
    }

    onErrorStateChanged: {
        screenCanvas.requestPaint()
        waveCanvas.requestPaint()
    }

    Connections {
        target: Theme
        function onThemeChanged() {
            screenCanvas.requestPaint()
            waveCanvas.requestPaint()
        }
    }

    Timer {
        interval: 55
        repeat: true
        running: splash.active && splash.visible
        onTriggered: {
            splash.frame += 1
            var secs = Math.max(0, (Date.now() - splash.startedAt) / 1000.0)
            splash.elapsedText = secs.toFixed(1) + "s"
            screenCanvas.requestPaint()
            waveCanvas.requestPaint()
        }
    }

    // Viewfinder display frame with vertical raster scan over the Omarchy pixel logo
    Canvas {
        id: screenCanvas
        Layout.alignment: Qt.AlignHCenter
        readonly property real padX: 28
        readonly property real padY: 22
        implicitWidth: splash.logoCols * splash.cellW + padX * 2
        implicitHeight: splash.logoRows * splash.cellH + padY * 2
        onWidthChanged: requestPaint()
        onHeightChanged: requestPaint()

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)

            var cw = splash.cellW
            var ch = splash.cellH
            var ox = padX
            var oy = padY
            var logoW = splash.logoCols * cw
            var logoH = splash.logoRows * ch

            // Subtle display frame + corner registration brackets
            var frameAlpha = Theme.isLight ? 0.14 : 0.16
            ctx.strokeStyle = splash.errorState
                ? Qt.alpha(Theme.red, 0.35)
                : Qt.alpha(Theme.foreground, frameAlpha)
            ctx.lineWidth = 1
            ctx.strokeRect(0.5, 0.5, width - 1, height - 1)

            // Crisp corner ticks in accent/cyan
            var tick = 10
            ctx.strokeStyle = splash.errorState
                ? Theme.red
                : (splash.active ? Theme.accent : Qt.alpha(Theme.foreground, 0.28))
            ctx.lineWidth = 1.5
            ctx.beginPath()
            // Top-left
            ctx.moveTo(0.5, tick); ctx.lineTo(0.5, 0.5); ctx.lineTo(tick, 0.5)
            // Top-right
            ctx.moveTo(width - tick, 0.5); ctx.lineTo(width - 0.5, 0.5); ctx.lineTo(width - 0.5, tick)
            // Bottom-left
            ctx.moveTo(0.5, height - tick); ctx.lineTo(0.5, height - 0.5); ctx.lineTo(tick, height - 0.5)
            // Bottom-right
            ctx.moveTo(width - tick, height - 0.5); ctx.lineTo(width - 0.5, height - 0.5); ctx.lineTo(width - 0.5, height - tick)
            ctx.stroke()

            // Faint CRT scanlines across the frame interior
            ctx.fillStyle = Qt.alpha(Theme.foreground, Theme.isLight ? 0.025 : 0.03)
            for (var sy = 4; sy < height - 4; sy += 4) {
                ctx.fillRect(2, sy, width - 4, 1)
            }

            // Vertical raster sweep position (in half-row pixel coordinates: 0..logoRows*2 + trail)
            var halfRows = splash.logoRows * 2
            var sweepSpan = halfRows + 14
            var scanY = (splash.frame * 0.75 + 6) % sweepSpan - 2 // in half-row units

            // Subtle horizontal raster beam glow spanning the display frame
            if (splash.active) {
                var beamPx = oy + scanY * (ch * 0.5)
                if (beamPx >= 4 && beamPx <= height - 4) {
                    var grad = ctx.createLinearGradient(0, beamPx - ch * 2.2, 0, beamPx + ch * 0.6)
                    grad.addColorStop(0.0, "transparent")
                    grad.addColorStop(0.75, Qt.alpha(Theme.accent, Theme.isLight ? 0.10 : 0.14))
                    grad.addColorStop(1.0, "transparent")
                    ctx.fillStyle = grad
                    ctx.fillRect(2, Math.max(2, beamPx - ch * 2.2), width - 4, ch * 2.8)

                    ctx.fillStyle = Qt.alpha(Theme.accent, Theme.isLight ? 0.35 : 0.45)
                    ctx.fillRect(6, beamPx, width - 12, 1)
                }
            }

            // Omarchy pixel-block logo illuminated by the vertical raster + subtle radial shimmer
            var gapX = cw >= 6 ? 1 : 0.5
            var gapY = cw >= 6 ? 1 : 0.5
            var baseColor = splash.errorState
                ? Qt.alpha(Theme.red, 0.38)
                : Qt.alpha(Theme.foreground, Theme.isLight ? 0.32 : 0.28)
            var accentTrail = Qt.alpha(Theme.accent, Theme.isLight ? 0.85 : 0.80)
            var cyanEdge = Theme.cyan
            var coreColor = Theme.foreground
            var cx = splash.logoCols * 0.5

            for (var r = 0; r < splash.logoRows; ++r) {
                var line = splash.fullLogo[r]
                var y = oy + r * ch
                for (var c = 0; c < line.length; ++c) {
                    var chRune = line.charAt(c)
                    if (chRune === " ") continue

                    var fill = baseColor
                    if (splash.active) {
                        // Half-row index for vertical scanline + gentle center-out curve
                        var curve = Math.abs(c - cx) * 0.045
                        var cellRow = r * 2 + (chRune === "▄" ? 1 : 0)
                        var behind = scanY - (cellRow + curve) // >0 means scanline just passed
                        if (behind >= -0.8 && behind <= 0.9) {
                            fill = coreColor
                        } else if (behind > 0.9 && behind <= 3.2) {
                            fill = accentTrail
                        } else if (behind > 3.2 && behind <= 6.2) {
                            fill = cyanEdge
                        } else if (behind > 6.2 && behind <= 9.5) {
                            fill = Qt.alpha(Theme.cyan, 0.48)
                        }
                    }
                    ctx.fillStyle = fill

                    var x = ox + c * cw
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

    // Symmetric display sync-pulse equalizer bar (ripples outward from center)
    Canvas {
        id: waveCanvas
        Layout.alignment: Qt.AlignHCenter
        visible: splash.active || splash.errorState
        implicitWidth: Math.min(280, screenCanvas.implicitWidth * 0.48)
        implicitHeight: 16
        onWidthChanged: requestPaint()

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)

            var cy = height * 0.5
            if (splash.errorState) {
                ctx.fillStyle = Qt.alpha(Theme.red, 0.55)
                ctx.fillRect(0, cy - 1, width, 2)
                return
            }

            var bars = 29
            var mid = (bars - 1) * 0.5
            var step = width / bars
            var bw = Math.max(2, step * 0.48)
            var t = splash.frame * 0.24

            for (var i = 0; i < bars; ++i) {
                var dist = Math.abs(i - mid)
                var env = Math.max(0.12, 1.0 - (dist / (mid + 1.5)))
                var wave = 0.5 + 0.5 * Math.sin(t - dist * 0.55)
                var amp = env * wave
                var bh = Math.max(2, amp * (height - 2))
                var x = i * step + (step - bw) * 0.5

                if (amp > 0.72) ctx.fillStyle = Theme.accent
                else if (amp > 0.42) ctx.fillStyle = Theme.cyan
                else ctx.fillStyle = Qt.alpha(Theme.foreground, Theme.isLight ? 0.26 : 0.22)

                ctx.fillRect(x, cy - bh * 0.5, bw, bh)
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
            color: Theme.accent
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
