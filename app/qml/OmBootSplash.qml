import QtQuick
import QtQuick.Layouts

// Frameless, gapless Omarchy pixel wordmark inspired by omarchy.org:
//   - "standby":    solid pixel wordmark with scattered pixels organically fading out and back in
//   - "paused":     same calm pixel fade tinted with warm amber accents
//   - "connecting": energetic vertical/diagonal illumination sweep + sync-wave bar
//   - "error":      muted red wordmark with faded dropouts
ColumnLayout {
    id: splash

    property string mode: "standby" // "connecting" | "standby" | "paused" | "error"
    property string label: "Connecting to screen"
    property real maxWidth: 680

    readonly property bool isConnecting: mode === "connecting"
    readonly property bool isStandby: mode === "standby"
    readonly property bool isPaused: mode === "paused"
    readonly property bool isError: mode === "error"
    readonly property bool animated: isConnecting || isStandby || isPaused

    property int frame: 0
    property double startedAt: Date.now()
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
    readonly property real cellW: Math.max(4, Math.min(7, Math.floor(Math.max(324, maxWidth - 32) / logoCols)))
    readonly property real cellH: cellW * 2

    spacing: 18

    function resetClock() {
        frame = 0
        startedAt = Date.now()
        elapsedText = "0.0s"
    }

    onModeChanged: {
        if (isConnecting) resetClock()
        else frame = 0
        logoCanvas.requestPaint()
        waveCanvas.requestPaint()
    }

    onVisibleChanged: {
        if (visible && isConnecting) {
            resetClock()
        }
    }

    Connections {
        target: Theme
        function onThemeChanged() {
            logoCanvas.requestPaint()
            waveCanvas.requestPaint()
        }
    }

    Timer {
        interval: splash.isConnecting ? 55 : 90
        repeat: true
        running: splash.animated && splash.visible
        onTriggered: {
            splash.frame += 1
            if (splash.isConnecting) {
                if (splash.startedAt <= 0) splash.startedAt = Date.now()
                var secs = Math.max(0, (Date.now() - splash.startedAt) / 1000.0)
                splash.elapsedText = secs.toFixed(1) + "s"
            }
            logoCanvas.requestPaint()
            if (splash.isConnecting) waveCanvas.requestPaint()
        }
    }

    // Gapless Omarchy pixel wordmark with organic per-pixel fadeouts
    Canvas {
        id: logoCanvas
        Layout.alignment: Qt.AlignHCenter
        implicitWidth: splash.logoCols * splash.cellW
        implicitHeight: splash.logoRows * splash.cellH
        onWidthChanged: requestPaint()
        onHeightChanged: requestPaint()

        // Deterministic 0..1 hash per half-cell so each pixel fades on its own calm rhythm
        function cellHash(col, halfRow, salt) {
            var n = Math.sin(col * 12.9898 + halfRow * 78.233 + salt * 37.719) * 43758.5453
            return n - Math.floor(n)
        }

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)

            var cw = splash.cellW
            var halfH = splash.cellH * 0.5
            var halfRows = splash.logoRows * 2
            var sweepSpan = halfRows + 14
            var scanY = (splash.frame * 0.75 + 6) % sweepSpan - 2
            var cx = splash.logoCols * 0.5
            var t = splash.frame * 0.055

            var baseTone = splash.isError ? Theme.red : Theme.foreground
            var accentTone = splash.isPaused ? Theme.yellow : Theme.accent
            var baseAlpha = splash.isError
                ? 0.42
                : (Theme.isLight ? 0.34 : 0.30)

            for (var r = 0; r < splash.logoRows; ++r) {
                var line = splash.fullLogo[r]
                for (var c = 0; c < line.length; ++c) {
                    var chRune = line.charAt(c)
                    if (chRune === " ") continue

                    // Split each character cell into its top/bottom square pixel halves
                    // so every pixel in the wordmark is completely gapless and can fade independently.
                    var drawTop = (chRune === "█" || chRune === "▀")
                    var drawBot = (chRune === "█" || chRune === "▄")

                    for (var h = 0; h < 2; ++h) {
                        if ((h === 0 && !drawTop) || (h === 1 && !drawBot)) continue
                        var hr = r * 2 + h
                        var fill = null

                        if (splash.isConnecting) {
                            var curve = Math.abs(c - cx) * 0.045
                            var behind = scanY - (hr + curve)
                            if (behind >= -0.8 && behind <= 0.9) {
                                fill = Theme.foreground
                            } else if (behind > 0.9 && behind <= 3.2) {
                                fill = Qt.alpha(Theme.accent, Theme.isLight ? 0.88 : 0.84)
                            } else if (behind > 3.2 && behind <= 6.2) {
                                fill = Theme.cyan
                            } else if (behind > 6.2 && behind <= 9.5) {
                                fill = Qt.alpha(Theme.cyan, 0.46)
                            } else {
                                var shimmer = 0.5 + 0.5 * Math.sin(t * 1.4 + cellHash(c, hr, 1) * 6.283)
                                fill = Qt.alpha(Theme.foreground, (Theme.isLight ? 0.16 : 0.14) + 0.16 * shimmer)
                            }
                        } else if (splash.isError) {
                            var errFade = cellHash(c, hr, 3) > 0.72 ? 0.14 : baseAlpha
                            fill = Qt.alpha(Theme.red, errFade)
                        } else {
                            // Standby / Paused: gapless wordmark where ~35% of pixels softly
                            // fade out and dissolve back in on staggered cycles, like omarchy.org.
                            var h1 = cellHash(c, hr, 1)
                            var h2 = cellHash(c, hr, 2)
                            var h3 = cellHash(c, hr, 3)
                            var speed = 0.45 + h2 * 0.85
                            var wave = 0.5 + 0.5 * Math.sin(t * speed + h1 * 6.28318)

                            var alpha = baseAlpha
                            if (h3 < 0.22) {
                                // Deep organic fadeout pixels (dissolve down near-invisible, then return)
                                var dip = Math.pow(wave, 2.4)
                                alpha = 0.04 + (baseAlpha - 0.04) * dip
                            } else if (h3 < 0.40) {
                                // Gentle breathing pixels
                                alpha = baseAlpha * (0.65 + 0.35 * wave)
                            }

                            if (h3 > 0.93 && wave > 0.72) {
                                // Occasional quiet accent/amber glint
                                var glint = (wave - 0.72) / 0.28
                                fill = Qt.alpha(accentTone, baseAlpha + glint * (Theme.isLight ? 0.34 : 0.30))
                            } else {
                                fill = Qt.alpha(baseTone, alpha)
                            }
                        }

                        ctx.fillStyle = fill
                        // Exact integer squares: gapless with zero semi-transparent overlap seams
                        ctx.fillRect(c * cw, hr * halfH, cw, halfH)
                    }
                }
            }
        }
    }

    // Symmetric display sync-pulse equalizer bar (connecting state only)
    Canvas {
        id: waveCanvas
        Layout.alignment: Qt.AlignHCenter
        visible: splash.isConnecting
        implicitWidth: Math.min(280, logoCanvas.implicitWidth * 0.48)
        implicitHeight: 16
        onWidthChanged: requestPaint()

        onPaint: {
            var ctx = getContext("2d")
            ctx.clearRect(0, 0, width, height)
            if (!splash.isConnecting) return

            var cy = height * 0.5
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
