import QtQuick
import QtQuick.Layouts

// Omarchy graphical display bezel: renders the signature pixel-block logo inside
// a crisp viewfinder frame across four states:
//   - "connecting": energetic vertical CRT raster sweep + center-out sync equalizer
//   - "standby":    powered-down phosphor glass with slow breathing glow + quiet flatline
//   - "paused":     warm amber suspended glow + steady standby heartbeat
//   - "error":      no-signal red frame
ColumnLayout {
    id: splash

    property string mode: "standby" // "connecting" | "standby" | "paused" | "error"
    property string label: "Connecting to screen"
    property string specText: ""
    property real maxWidth: 680

    readonly property bool isConnecting: mode === "connecting"
    readonly property bool isStandby: mode === "standby"
    readonly property bool isPaused: mode === "paused"
    readonly property bool isError: mode === "error"
    readonly property bool animated: isConnecting || isStandby || isPaused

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

    spacing: 16

    onModeChanged: {
        frame = 0
        if (isConnecting) {
            startedAt = Date.now()
            elapsedText = "0.0s"
        }
        screenCanvas.requestPaint()
        waveCanvas.requestPaint()
    }

    onSpecTextChanged: screenCanvas.requestPaint()

    Connections {
        target: Theme
        function onThemeChanged() {
            screenCanvas.requestPaint()
            waveCanvas.requestPaint()
        }
    }

    Timer {
        interval: splash.isConnecting ? 55 : 80
        repeat: true
        running: splash.animated && splash.visible
        onTriggered: {
            splash.frame += 1
            if (splash.isConnecting) {
                var secs = Math.max(0, (Date.now() - splash.startedAt) / 1000.0)
                splash.elapsedText = secs.toFixed(1) + "s"
            }
            screenCanvas.requestPaint()
            waveCanvas.requestPaint()
        }
    }

    // Viewfinder display frame with Omarchy pixel-block logo
    Canvas {
        id: screenCanvas
        Layout.alignment: Qt.AlignHCenter
        readonly property real padX: 28
        readonly property real padTop: 32
        readonly property real padBottom: 22
        implicitWidth: splash.logoCols * splash.cellW + padX * 2
        implicitHeight: splash.logoRows * splash.cellH + padTop + padBottom
        onWidthChanged: requestPaint()
        onHeightChanged: requestPaint()

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)

            var cw = splash.cellW
            var ch = splash.cellH
            var ox = padX
            var oy = padTop
            var breath = 0.5 + 0.5 * Math.sin(splash.frame * 0.085)

            // Recessed display glass tint so the bezel feels like a physical monitor
            var glassGrad = ctx.createRadialGradient(
                width * 0.5, height * 0.52, Math.min(width, height) * 0.08,
                width * 0.5, height * 0.52, width * 0.62
            )
            if (splash.isConnecting) {
                glassGrad.addColorStop(0.0, Qt.alpha(Theme.accent, Theme.isLight ? 0.06 : 0.07))
                glassGrad.addColorStop(1.0, Qt.alpha(Theme.foreground, Theme.isLight ? 0.025 : 0.02))
            } else if (splash.isPaused) {
                glassGrad.addColorStop(0.0, Qt.alpha(Theme.yellow, (Theme.isLight ? 0.04 : 0.05) * (0.6 + 0.4 * breath)))
                glassGrad.addColorStop(1.0, Qt.alpha(Theme.foreground, Theme.isLight ? 0.02 : 0.015))
            } else if (splash.isError) {
                glassGrad.addColorStop(0.0, Qt.alpha(Theme.red, 0.06))
                glassGrad.addColorStop(1.0, Qt.alpha(Theme.foreground, 0.02))
            } else {
                glassGrad.addColorStop(0.0, Qt.alpha(Theme.foreground, (Theme.isLight ? 0.04 : 0.038) + 0.014 * breath))
                glassGrad.addColorStop(1.0, Qt.alpha(Theme.foreground, Theme.isLight ? 0.012 : 0.01))
            }
            ctx.fillStyle = glassGrad
            ctx.fillRect(1, 1, width - 2, height - 2)

            // Subtle outer bezel hairline
            var frameAlpha = Theme.isLight ? 0.14 : 0.15
            ctx.strokeStyle = splash.isError
                ? Qt.alpha(Theme.red, 0.35)
                : (splash.isPaused ? Qt.alpha(Theme.yellow, 0.24) : Qt.alpha(Theme.foreground, frameAlpha))
            ctx.lineWidth = 1
            ctx.strokeRect(0.5, 0.5, width - 1, height - 1)

            // Crisp corner registration brackets
            var tick = 10
            ctx.strokeStyle = splash.isError
                ? Theme.red
                : (splash.isConnecting
                    ? Theme.accent
                    : (splash.isPaused
                        ? Qt.alpha(Theme.yellow, 0.55 + 0.3 * breath)
                        : Qt.alpha(Theme.foreground, Theme.isLight ? (0.28 + 0.12 * breath) : (0.26 + 0.14 * breath))))
            ctx.lineWidth = 1.5
            ctx.beginPath()
            ctx.moveTo(0.5, tick); ctx.lineTo(0.5, 0.5); ctx.lineTo(tick, 0.5)
            ctx.moveTo(width - tick, 0.5); ctx.lineTo(width - 0.5, 0.5); ctx.lineTo(width - 0.5, tick)
            ctx.moveTo(0.5, height - tick); ctx.lineTo(0.5, height - 0.5); ctx.lineTo(tick, height - 0.5)
            ctx.moveTo(width - tick, height - 0.5); ctx.lineTo(width - 0.5, height - 0.5); ctx.lineTo(width - 0.5, height - tick)
            ctx.stroke()

            // Faint CRT scanlines across the glass
            ctx.fillStyle = Qt.alpha(Theme.foreground, Theme.isLight ? 0.028 : 0.032)
            for (var sy = 4; sy < height - 4; sy += 4) {
                ctx.fillRect(2, sy, width - 4, 1)
            }

            // Miniature bezel header telemetry (status LED + tag on left, specs on right)
            var ledColor = splash.isError
                ? Theme.red
                : (splash.isConnecting
                    ? Theme.accent
                    : (splash.isPaused
                        ? Theme.yellow
                        : Qt.alpha(Theme.foreground, Theme.isLight ? 0.48 : 0.42)))
            var ledAlpha = splash.isConnecting ? 1.0 : (splash.isError ? 0.9 : (0.45 + 0.55 * breath))
            var statusTag = splash.isError
                ? "NO SIGNAL"
                : (splash.isConnecting
                    ? "SIGNAL LOCK"
                    : (splash.isPaused ? "PAUSED" : "POWER OFF"))

            ctx.fillStyle = Qt.alpha(ledColor, ledAlpha)
            ctx.beginPath()
            ctx.arc(16, 15, 2.5, 0, Math.PI * 2)
            ctx.fill()

            ctx.font = "10px \"" + Theme.monoFont + "\""
            ctx.textBaseline = "middle"
            ctx.textAlign = "left"
            ctx.fillStyle = splash.isError
                ? Qt.alpha(Theme.red, 0.85)
                : (splash.isPaused
                    ? Qt.alpha(Theme.yellow, 0.85)
                    : Qt.alpha(Theme.foreground, Theme.isLight ? 0.48 : 0.42))
            ctx.fillText(statusTag, 24, 15)

            if (splash.specText.length > 0) {
                ctx.textAlign = "right"
                ctx.fillStyle = Qt.alpha(Theme.foreground, Theme.isLight ? 0.42 : 0.36)
                ctx.fillText(splash.specText, width - 14, 15)
            }

            // Active vertical raster sweep beam (connecting mode)
            var halfRows = splash.logoRows * 2
            var sweepSpan = halfRows + 14
            var scanY = (splash.frame * 0.75 + 6) % sweepSpan - 2

            if (splash.isConnecting) {
                var beamPx = oy + scanY * (ch * 0.5)
                if (beamPx >= 24 && beamPx <= height - 4) {
                    var grad = ctx.createLinearGradient(0, beamPx - ch * 2.2, 0, beamPx + ch * 0.6)
                    grad.addColorStop(0.0, "transparent")
                    grad.addColorStop(0.75, Qt.alpha(Theme.accent, Theme.isLight ? 0.10 : 0.14))
                    grad.addColorStop(1.0, "transparent")
                    ctx.fillStyle = grad
                    ctx.fillRect(2, Math.max(24, beamPx - ch * 2.2), width - 4, ch * 2.8)

                    ctx.fillStyle = Qt.alpha(Theme.accent, Theme.isLight ? 0.35 : 0.45)
                    ctx.fillRect(6, beamPx, width - 12, 1)
                }
            }

            // Omarchy pixel-block logo
            var gapX = cw >= 6 ? 1 : 0.5
            var gapY = cw >= 6 ? 1 : 0.5
            var baseColor = splash.isError
                ? Qt.alpha(Theme.red, 0.36)
                : Qt.alpha(Theme.foreground, Theme.isLight ? 0.24 : 0.20)
            var accentTrail = Qt.alpha(Theme.accent, Theme.isLight ? 0.85 : 0.80)
            var cyanEdge = Theme.cyan
            var coreColor = Theme.foreground
            var cx = splash.logoCols * 0.5
            var standbySweep = ((splash.frame * 0.45) % (splash.logoCols + 46)) - 23

            for (var r = 0; r < splash.logoRows; ++r) {
                var line = splash.fullLogo[r]
                var y = oy + r * ch
                for (var c = 0; c < line.length; ++c) {
                    var chRune = line.charAt(c)
                    if (chRune === " ") continue

                    var fill = baseColor
                    if (splash.isConnecting) {
                        var curve = Math.abs(c - cx) * 0.045
                        var cellRow = r * 2 + (chRune === "▄" ? 1 : 0)
                        var behind = scanY - (cellRow + curve)
                        if (behind >= -0.8 && behind <= 0.9) {
                            fill = coreColor
                        } else if (behind > 0.9 && behind <= 3.2) {
                            fill = accentTrail
                        } else if (behind > 3.2 && behind <= 6.2) {
                            fill = cyanEdge
                        } else if (behind > 6.2 && behind <= 9.5) {
                            fill = Qt.alpha(Theme.cyan, 0.48)
                        }
                    } else if (splash.isStandby || splash.isPaused) {
                        // Calm diagonal sheen drifting across dormant phosphor pixels
                        var diagDist = Math.abs((c - r * 2.2) - standbySweep)
                        var sheen = Math.max(0.0, 1.0 - diagDist / 16.0)
                        var glowTone = splash.isPaused ? Theme.yellow : Theme.accent
                        if (sheen > 0.02) {
                            var sheenAlpha = (Theme.isLight ? 0.26 : 0.22) + sheen * (Theme.isLight ? 0.34 : 0.36)
                            fill = Qt.alpha(glowTone, sheenAlpha)
                        } else {
                            var idleAlpha = (Theme.isLight ? 0.22 : 0.17) + 0.05 * breath
                            fill = Qt.alpha(Theme.foreground, idleAlpha)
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

    // Signal monitor bar: active equalizer when connecting, quiet standby heartbeat when stopped/paused
    Canvas {
        id: waveCanvas
        Layout.alignment: Qt.AlignHCenter
        implicitWidth: Math.min(280, screenCanvas.implicitWidth * 0.48)
        implicitHeight: 16
        onWidthChanged: requestPaint()

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)

            var cy = height * 0.5
            if (splash.isError) {
                ctx.fillStyle = Qt.alpha(Theme.red, 0.55)
                ctx.fillRect(0, cy - 1, width, 2)
                return
            }

            var bars = 29
            var mid = (bars - 1) * 0.5
            var step = width / bars
            var bw = Math.max(2, step * 0.48)

            if (splash.isConnecting) {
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
                return
            }

            // Dormant flatline pips with a quiet periodic center pulse
            var pulsePhase = (splash.frame % 48) / 48.0 // 0..1 cycle (~3.8s)
            var ringRadius = pulsePhase * (mid + 4)
            var tone = splash.isPaused ? Theme.yellow : Theme.accent
            for (var j = 0; j < bars; ++j) {
                var d = Math.abs(j - mid)
                var ring = Math.max(0.0, 1.0 - Math.abs(d - ringRadius) / 2.2) * Math.max(0.0, 1.0 - pulsePhase * 1.15)
                var h = 2 + ring * 5
                var bx = j * step + (step - bw) * 0.5
                ctx.fillStyle = ring > 0.12
                    ? Qt.alpha(tone, 0.35 + 0.55 * ring)
                    : Qt.alpha(Theme.foreground, Theme.isLight ? 0.16 : 0.14)
                ctx.fillRect(bx, cy - h * 0.5, bw, h)
            }
        }
    }

    RowLayout {
        Layout.alignment: Qt.AlignHCenter
        visible: splash.isConnecting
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
