#include "desktop_item.h"

#include <QClipboard>
#include <QFocusEvent>
#include <QGuiApplication>
#include <QHoverEvent>
#include <QKeyEvent>
#include <QMouseEvent>
#include <QPainter>
#include <QQuickWindow>
#include <QWheelEvent>

#include <algorithm>
#include <cmath>

namespace omamox {

namespace {

uint32_t qtKeyToX11Keysym(const QKeyEvent* ev) {
    if (ev->nativeVirtualKey() != 0) {
        return ev->nativeVirtualKey();
    }
    switch (ev->key()) {
    case Qt::Key_Backspace: return 0xff08;
    case Qt::Key_Tab:       return 0xff09;
    case Qt::Key_Return:
    case Qt::Key_Enter:     return 0xff0d;
    case Qt::Key_Escape:    return 0xff1b;
    case Qt::Key_Delete:    return 0xffff;
    case Qt::Key_Home:      return 0xff50;
    case Qt::Key_Left:      return 0xff51;
    case Qt::Key_Up:        return 0xff52;
    case Qt::Key_Right:     return 0xff53;
    case Qt::Key_Down:      return 0xff54;
    case Qt::Key_PageUp:    return 0xff55;
    case Qt::Key_PageDown:  return 0xff56;
    case Qt::Key_End:       return 0xff57;
    case Qt::Key_Insert:    return 0xff63;
    case Qt::Key_Shift:     return 0xffe1;
    case Qt::Key_Control:   return 0xffe3;
    case Qt::Key_Meta:      return 0xffeb;
    case Qt::Key_Alt:       return 0xffe9;
    case Qt::Key_F1:        return 0xffbe;
    case Qt::Key_F2:        return 0xffbf;
    case Qt::Key_F3:        return 0xffc0;
    case Qt::Key_F4:        return 0xffc1;
    case Qt::Key_F5:        return 0xffc2;
    case Qt::Key_F6:        return 0xffc3;
    case Qt::Key_F7:        return 0xffc4;
    case Qt::Key_F8:        return 0xffc5;
    case Qt::Key_F9:        return 0xffc6;
    case Qt::Key_F10:       return 0xffc7;
    case Qt::Key_F11:       return 0xffc8;
    case Qt::Key_F12:       return 0xffc9;
    default: break;
    }
    const QString text = ev->text();
    if (!text.isEmpty()) {
        const char32_t u = text.at(0).unicode();
        if (u >= 0x20 && u <= 0x7e) return static_cast<uint32_t>(u);
    }
    return 0;
}

uint32_t qtKeyToEvdev(const QKeyEvent* ev) {
    // On Linux Wayland/X11, Qt nativeScanCode is XKB keycode = Linux evdev + 8.
    const quint32 sc = ev->nativeScanCode();
    if (sc >= 8) {
        return sc - 8;
    }
    return 0;
}

uint32_t qtButtonToLinux(Qt::MouseButton btn) {
    switch (btn) {
    case Qt::LeftButton:    return 0x110; // BTN_LEFT
    case Qt::RightButton:   return 0x111; // BTN_RIGHT
    case Qt::MiddleButton:  return 0x112; // BTN_MIDDLE
    case Qt::BackButton:    return 0x113; // BTN_SIDE
    case Qt::ForwardButton: return 0x114; // BTN_EXTRA
    default: return 0;
    }
}

} // namespace

DesktopItem::DesktopItem(QQuickItem* parent) : QQuickPaintedItem(parent) {
    setAcceptedMouseButtons(Qt::AllButtons);
    setAcceptHoverEvents(true);
    setFlag(ItemAcceptsInputMethod, false);
    setActiveFocusOnTab(true);
    setOpaquePainting(true);

    m_resizeTimer.setSingleShot(true);
    m_resizeTimer.setInterval(120);
    connect(&m_resizeTimer, &QTimer::timeout, this, [this]() {
        if (m_backend == QLatin1String("gliff") && m_gliff.isConnected() && width() >= 320 && height() >= 240) {
            const qreal dpr = window() ? window()->effectiveDevicePixelRatio() : 1.0;
            m_gliff.sendResize(static_cast<int>(std::round(width() * dpr)),
                               static_cast<int>(std::round(height() * dpr)),
                               static_cast<float>(dpr));
        }
    });

    m_reconnectTimer.setSingleShot(true);
    connect(&m_reconnectTimer, &QTimer::timeout, this, [this]() {
        if (m_spec.isEmpty()) return;
        if (m_pinnedBackend == QLatin1String("gliff") && gliffAvailable()) {
            startGliff();
        } else if (m_pinnedBackend == QLatin1String("vnc") && vncAvailable()) {
            startVnc();
        } else if (!m_preferVnc && gliffAvailable()) {
            startGliff();
        } else if (vncAvailable()) {
            startVnc();
        } else if (gliffAvailable()) {
            startGliff();
        }
    });

    m_gliffUpgradeTimer.setSingleShot(true);
    connect(&m_gliffUpgradeTimer, &QTimer::timeout, this, [this]() {
        if (m_backend != QLatin1String("vnc") || m_preferVnc || !m_pinnedBackend.isEmpty() || !gliffAvailable()) {
            return;
        }
        ++m_gliffUpgradeAttempts;
        m_gliffUpgradeProbing = true;
        startGliff(true);
    });

    connect(&m_gliff, &GliffClient::connected, this, [this](const QString& info) {
        m_reconnectTimer.stop();
        m_gliffUpgradeTimer.stop();
        m_reconnectAttempts = 0;
        m_gliffUpgradeProbing = false;
        m_gliffUpgradeAttempts = 0;
        if (m_vnc.isConnected()) {
            for (const uint32_t sym : m_pressedVncKeys) {
                m_vnc.sendKeyEvent(sym, false);
            }
            m_pressedVncKeys.clear();
            m_vnc.stop();
        }
        setState(QStringLiteral("gliff"), info);
    });
    connect(&m_gliff, &GliffClient::frameReady, this, [this](const QImage& img) {
        const bool had = !m_frame.isNull();
        m_frame = img;
        update();
        if (had != !m_frame.isNull()) {
            emit stateChanged();
            syncShortcutInhibit();
        }
    });
    connect(&m_gliff, &GliffClient::cursorChanged, this,
            [this](const QImage& shape, const QPoint& hotspot, double x, double y, bool visible) {
        m_cursorShape = shape;
        m_cursorHotspot = hotspot;
        m_cursorX = x;
        m_cursorY = y;
        m_cursorVisible = visible;
        update();
    });
    connect(&m_gliff, &GliffClient::failed, this, [this](const QString& reason) {
        m_pressedGliffKeys.clear();
        if (m_gliffUpgradeProbing) {
            m_gliffUpgradeProbing = false;
            scheduleGliffUpgrade();
            return;
        }
        if (m_allowFallback && vncAvailable()) {
            startVnc(reason);
        } else {
            scheduleReconnect(reason);
        }
    });

    connect(&m_vnc, &VncClient::connected, this, [this](const QString& info) {
        m_reconnectTimer.stop();
        m_reconnectAttempts = 0;
        setState(QStringLiteral("vnc"), info);
        scheduleGliffUpgrade();
    });
    connect(&m_vnc, &VncClient::frameReady, this, [this](const QImage& img) {
        if (m_backend == QLatin1String("gliff")) return;
        const bool had = !m_frame.isNull();
        m_frame = img;
        update();
        if (had != !m_frame.isNull()) {
            emit stateChanged();
            syncShortcutInhibit();
        }
    });
    connect(&m_vnc, &VncClient::failed, this, [this](const QString& reason) {
        m_pressedVncKeys.clear();
        scheduleReconnect(reason);
    });
}

DesktopItem::~DesktopItem() {
    disconnect(m_windowActiveConn);
    disconnect(m_windowVisibleConn);
    stop();
}

void DesktopItem::setBackgroundColor(const QColor& c) {
    if (m_bg != c) {
        m_bg = c;
        emit appearanceChanged();
        update();
    }
}

void DesktopItem::setState(const QString& backend, const QString& status) {
    if (m_backend != backend || m_statusText != status) {
        m_backend = backend;
        m_statusText = status;
        emit stateChanged();
        syncShortcutInhibit();
    }
}

void DesktopItem::syncShortcutInhibit() {
    QQuickWindow* win = window();
    const bool connected = (m_backend == QLatin1String("gliff") || m_backend == QLatin1String("vnc"));
    const bool shouldInhibit =
        connected && hasFrame() && isVisible() && hasActiveFocus() && win && win->isVisible() && win->isActive();
    const bool captured = m_shortcutInhibitor.setInhibited(win, shouldInhibit);
    if (m_shortcutsCaptured != captured) {
        m_shortcutsCaptured = captured;
        emit shortcutsCapturedChanged();
    }
}

void DesktopItem::start(const QVariantMap& spec) {
    stop();
    m_spec = spec;
    m_gliffProgram = spec.value(QStringLiteral("gliffProgram")).toString();
    m_gliffArgs = spec.value(QStringLiteral("gliffArgs")).toStringList();
    m_vncLocalSocket = spec.value(QStringLiteral("vncLocalSocket")).toString();
    m_vncWsUrl = spec.value(QStringLiteral("vncWsUrl")).toString();
    m_vncToken = spec.value(QStringLiteral("vncToken")).toString();
    m_preferVnc = spec.value(QStringLiteral("preferVnc")).toBool();
    m_allowFallback = true;
    m_pinnedBackend.clear();
    m_reconnectAttempts = 0;

    const QString err = spec.value(QStringLiteral("error")).toString();
    if (!err.isEmpty()) {
        setState(QStringLiteral("error"), err);
        return;
    }

    if (!m_preferVnc && gliffAvailable()) {
        startGliff();
    } else if (vncAvailable()) {
        startVnc();
    } else if (gliffAvailable()) {
        startGliff();
    } else {
        setState(QStringLiteral("error"), QStringLiteral("No desktop backend available for this VM"));
    }
}

void DesktopItem::stop() {
    m_resizeTimer.stop();
    m_reconnectTimer.stop();
    m_gliffUpgradeTimer.stop();
    m_reconnectAttempts = 0;
    m_gliffUpgradeProbing = false;
    m_gliffUpgradeAttempts = 0;
    releasePressedKeys();
    m_gliff.stop();
    m_vnc.stop();
    m_frame = QImage();
    m_cursorVisible = false;
    setState(QStringLiteral("idle"), QString());
    syncShortcutInhibit();
    update();
}

void DesktopItem::reconnect() {
    if (!m_spec.isEmpty()) {
        start(m_spec);
    }
}

void DesktopItem::switchBackend(const QString& mode) {
    m_reconnectTimer.stop();
    m_gliffUpgradeTimer.stop();
    m_reconnectAttempts = 0;
    m_gliffUpgradeProbing = false;
    m_gliffUpgradeAttempts = 0;
    releasePressedKeys();
    if (mode == QLatin1String("gliff") && gliffAvailable()) {
        m_gliff.stop();
        m_vnc.stop();
        m_frame = QImage();
        m_allowFallback = false;
        m_pinnedBackend = QStringLiteral("gliff");
        startGliff();
    } else if (mode == QLatin1String("vnc") && vncAvailable()) {
        m_gliff.stop();
        m_vnc.stop();
        m_frame = QImage();
        m_allowFallback = false;
        m_pinnedBackend = QStringLiteral("vnc");
        startVnc();
    } else {
        m_allowFallback = true;
        m_pinnedBackend.clear();
        reconnect();
    }
}

void DesktopItem::pasteClipboard() {
    auto* cb = QGuiApplication::clipboard();
    if (!cb) return;
    const QString text = cb->text();
    if (text.isEmpty()) return;

    if (m_backend == QLatin1String("vnc") && m_vnc.isConnected()) {
        m_vnc.sendClientCutText(text);
        m_vnc.sendTextAsKeys(text);
    }
}

void DesktopItem::scheduleReconnect(const QString& reason) {
    constexpr int kMaxAutoRetries = 5;
    static constexpr int kBackoffMs[kMaxAutoRetries] = {1200, 2000, 3000, 4000, 5000};

    if (!m_spec.isEmpty() && (gliffAvailable() || vncAvailable()) && m_reconnectAttempts < kMaxAutoRetries) {
        const int delayMs = kBackoffMs[m_reconnectAttempts];
        ++m_reconnectAttempts;
        m_frame = QImage();
        m_cursorVisible = false;
        update();
        setState(QStringLiteral("connecting"),
                 QStringLiteral("Reconnecting to screen (%1/%2)…").arg(m_reconnectAttempts).arg(kMaxAutoRetries));
        m_reconnectTimer.start(delayMs);
        return;
    }

    m_frame = QImage();
    m_cursorVisible = false;
    update();
    setState(QStringLiteral("error"), reason);
}

void DesktopItem::releasePressedKeys() {
    if (m_gliff.isConnected()) {
        for (const uint32_t code : m_pressedGliffKeys) {
            m_gliff.sendKey(code, false);
        }
    }
    m_pressedGliffKeys.clear();

    if (m_vnc.isConnected()) {
        for (const uint32_t sym : m_pressedVncKeys) {
            m_vnc.sendKeyEvent(sym, false);
        }
    }
    m_pressedVncKeys.clear();
}

void DesktopItem::scheduleGliffUpgrade() {
    constexpr int kMaxGliffUpgradeAttempts = 20;
    if (m_backend != QLatin1String("vnc") || m_preferVnc || !m_pinnedBackend.isEmpty() || !gliffAvailable()) {
        return;
    }
    if (m_gliffUpgradeAttempts >= kMaxGliffUpgradeAttempts) {
        return;
    }
    m_gliffUpgradeTimer.start(m_gliffUpgradeAttempts == 0 ? 2500 : 3000);
}

void DesktopItem::startGliff(bool silentUpgrade) {
    if (!silentUpgrade) {
        setState(QStringLiteral("connecting"), QStringLiteral("Connecting to screen…"));
    }
    const qreal dpr = window() ? window()->effectiveDevicePixelRatio() : 1.0;
    const int w = width() >= 320 ? static_cast<int>(std::round(width() * dpr)) : 1280;
    const int h = height() >= 240 ? static_cast<int>(std::round(height() * dpr)) : 800;
    m_gliff.start(m_gliffProgram, m_gliffArgs, w, h, static_cast<float>(dpr));
}

void DesktopItem::startVnc(const QString& fallbackReason) {
    setState(QStringLiteral("connecting"), QStringLiteral("Connecting to screen…"));
    if (!m_vncLocalSocket.isEmpty()) {
        m_vnc.startLocal(m_vncLocalSocket);
    } else if (!m_vncWsUrl.isEmpty()) {
        m_vnc.startWebSocket(m_vncWsUrl, m_vncToken);
    } else {
        setState(QStringLiteral("error"), fallbackReason.isEmpty() ? QStringLiteral("Display unavailable") : fallbackReason);
    }
}

QRectF DesktopItem::targetRect() const {
    if (m_frame.isNull() || width() <= 0 || height() <= 0) {
        return QRectF();
    }
    const qreal fw = m_frame.width();
    const qreal fh = m_frame.height();
    const qreal scale = std::min(width() / fw, height() / fh);
    const qreal tw = fw * scale;
    const qreal th = fh * scale;
    return QRectF((width() - tw) * 0.5, (height() - th) * 0.5, tw, th);
}

bool DesktopItem::mapPoint(const QPointF& itemPos, double* outX, double* outY) const {
    const QRectF r = targetRect();
    if (r.isEmpty()) return false;
    const double nx = std::clamp((itemPos.x() - r.x()) / r.width(), 0.0, 1.0);
    const double ny = std::clamp((itemPos.y() - r.y()) / r.height(), 0.0, 1.0);
    if (m_backend == QLatin1String("gliff")) {
        *outX = nx * m_gliff.logicalWidth();
        *outY = ny * m_gliff.logicalHeight();
    } else {
        *outX = nx * m_frame.width();
        *outY = ny * m_frame.height();
    }
    return true;
}

uint8_t DesktopItem::qtButtonsToVncMask(Qt::MouseButtons buttons) const {
    uint8_t mask = 0;
    if (buttons & Qt::LeftButton) mask |= 1 << 0;
    if (buttons & Qt::MiddleButton) mask |= 1 << 1;
    if (buttons & Qt::RightButton) mask |= 1 << 2;
    return mask;
}

void DesktopItem::paint(QPainter* painter) {
    painter->fillRect(boundingRect(), m_bg);
    if (m_frame.isNull()) return;

    const QRectF dst = targetRect();
    painter->setRenderHint(QPainter::SmoothPixmapTransform, true);
    painter->drawImage(dst, m_frame);

    if (m_backend == QLatin1String("gliff") && m_cursorVisible && !m_cursorShape.isNull()) {
        const double lw = m_gliff.logicalWidth();
        const double lh = m_gliff.logicalHeight();
        if (lw > 0 && lh > 0) {
            const qreal sx = dst.width() / lw;
            const qreal sy = dst.height() / lh;
            const qreal cx = dst.x() + (m_cursorX - m_cursorHotspot.x()) * sx;
            const qreal cy = dst.y() + (m_cursorY - m_cursorHotspot.y()) * sy;
            painter->drawImage(QRectF(cx, cy, m_cursorShape.width() * sx, m_cursorShape.height() * sy), m_cursorShape);
        }
    }
}

void DesktopItem::geometryChange(const QRectF& newGeometry, const QRectF& oldGeometry) {
    QQuickPaintedItem::geometryChange(newGeometry, oldGeometry);
    if (newGeometry.size() != oldGeometry.size()) {
        if (m_backend == QLatin1String("gliff") && m_gliff.isConnected()) {
            m_resizeTimer.start();
        }
        update();
    }
}

void DesktopItem::hoverMoveEvent(QHoverEvent* ev) {
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff")) {
        m_gliff.sendPointerMotion(x, y);
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), 0);
    }
}

void DesktopItem::mouseMoveEvent(QMouseEvent* ev) {
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff")) {
        m_gliff.sendPointerMotion(x, y);
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), qtButtonsToVncMask(ev->buttons()));
    }
}

void DesktopItem::mousePressEvent(QMouseEvent* ev) {
    forceActiveFocus();
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff")) {
        m_gliff.sendPointerMotion(x, y);
        const uint32_t btn = qtButtonToLinux(ev->button());
        if (btn != 0) m_gliff.sendPointerButton(btn, true);
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), qtButtonsToVncMask(ev->buttons()));
    }
    ev->accept();
}

void DesktopItem::mouseReleaseEvent(QMouseEvent* ev) {
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff")) {
        m_gliff.sendPointerMotion(x, y);
        const uint32_t btn = qtButtonToLinux(ev->button());
        if (btn != 0) m_gliff.sendPointerButton(btn, false);
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), qtButtonsToVncMask(ev->buttons()));
    }
    ev->accept();
}

void DesktopItem::wheelEvent(QWheelEvent* ev) {
    const QPoint angle = ev->angleDelta();
    if (m_backend == QLatin1String("gliff")) {
        if (angle.y() != 0) {
            const int steps = -angle.y() / 120;
            m_gliff.sendPointerAxis(0, -angle.y() / 8.0, steps != 0, steps, false);
        }
        if (angle.x() != 0) {
            const int steps = -angle.x() / 120;
            m_gliff.sendPointerAxis(1, -angle.x() / 8.0, steps != 0, steps, false);
        }
    } else if (m_backend == QLatin1String("vnc")) {
        double x = 0, y = 0;
        if (mapPoint(ev->position(), &x, &y)) {
            const uint8_t base = qtButtonsToVncMask(ev->buttons());
            const uint8_t wheelBit = angle.y() > 0 ? (1 << 3) : (angle.y() < 0 ? (1 << 4) : 0);
            if (wheelBit != 0) {
                m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), base | wheelBit);
                m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), base);
            }
        }
    }
    ev->accept();
}

bool DesktopItem::event(QEvent* ev) {
    // Intercept Tab/Backtab before Qt Quick focus traversal steals it from the VM screen
    if ((ev->type() == QEvent::KeyPress || ev->type() == QEvent::KeyRelease) &&
        (m_backend == QLatin1String("gliff") || m_backend == QLatin1String("vnc"))) {
        auto* ke = static_cast<QKeyEvent*>(ev);
        if (ke->key() == Qt::Key_Tab || ke->key() == Qt::Key_Backtab) {
            if (ev->type() == QEvent::KeyPress) keyPressEvent(ke);
            else keyReleaseEvent(ke);
            return ke->isAccepted();
        }
    }
    return QQuickPaintedItem::event(ev);
}

void DesktopItem::itemChange(ItemChange change, const ItemChangeData& value) {
    QQuickPaintedItem::itemChange(change, value);
    if (change == ItemVisibleHasChanged) {
        if (!value.boolValue) {
            releasePressedKeys();
        }
        syncShortcutInhibit();
    } else if (change == ItemSceneChange) {
        disconnect(m_windowActiveConn);
        disconnect(m_windowVisibleConn);
        if (QQuickWindow* win = value.window) {
            m_windowActiveConn = connect(win, &QWindow::activeChanged, this, [this]() {
                if (!window() || !window()->isActive()) {
                    releasePressedKeys();
                }
                syncShortcutInhibit();
            });
            m_windowVisibleConn = connect(win, &QWindow::visibleChanged, this, [this]() {
                if (!window() || !window()->isVisible()) {
                    releasePressedKeys();
                }
                syncShortcutInhibit();
            });
        }
        syncShortcutInhibit();
    }
}

void DesktopItem::keyPressEvent(QKeyEvent* ev) {
    // Shift+Escape releases keyboard/shortcut capture back to the host (matching gliff).
    const Qt::KeyboardModifiers modMask =
        Qt::ShiftModifier | Qt::ControlModifier | Qt::AltModifier | Qt::MetaModifier;
    if (ev->key() == Qt::Key_Escape && (ev->modifiers() & modMask) == Qt::ShiftModifier) {
        if (!ev->isAutoRepeat()) {
            releasePressedKeys();
            setFocus(false);
            syncShortcutInhibit();
            emit shortcutsReleased();
        }
        ev->accept();
        return;
    }

    if (m_backend == QLatin1String("gliff")) {
        const uint32_t code = qtKeyToEvdev(ev);
        if (code != 0) {
            m_pressedGliffKeys.insert(code);
            m_gliff.sendKey(code, true);
        }
        ev->accept();
    } else if (m_backend == QLatin1String("vnc")) {
        const Qt::KeyboardModifiers mods = ev->modifiers();
        if ((mods & Qt::ControlModifier) && (mods & Qt::ShiftModifier) && !(mods & Qt::AltModifier) &&
            ev->key() == Qt::Key_V) {
            releasePressedKeys();
            pasteClipboard();
            ev->accept();
            return;
        }
        const uint32_t sym = qtKeyToX11Keysym(ev);
        if (sym != 0) {
            m_pressedVncKeys.insert(sym);
            m_vnc.sendKeyEvent(sym, true);
        }
        ev->accept();
    }
}

void DesktopItem::keyReleaseEvent(QKeyEvent* ev) {
    if (m_backend == QLatin1String("gliff")) {
        const uint32_t code = qtKeyToEvdev(ev);
        if (code != 0) {
            m_pressedGliffKeys.remove(code);
            m_gliff.sendKey(code, false);
        }
        ev->accept();
    } else if (m_backend == QLatin1String("vnc")) {
        const uint32_t sym = qtKeyToX11Keysym(ev);
        if (sym != 0) {
            m_pressedVncKeys.remove(sym);
            m_vnc.sendKeyEvent(sym, false);
        }
        ev->accept();
    }
}

void DesktopItem::focusInEvent(QFocusEvent* ev) {
    QQuickPaintedItem::focusInEvent(ev);
    syncShortcutInhibit();
}

void DesktopItem::focusOutEvent(QFocusEvent* ev) {
    releasePressedKeys();
    QQuickPaintedItem::focusOutEvent(ev);
    syncShortcutInhibit();
}

} // namespace omamox
