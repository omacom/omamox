#include "desktop_item.h"

#include <QClipboard>
#include <QCursor>
#include <QFocusEvent>
#include <QGuiApplication>
#include <QHoverEvent>
#include <QKeyEvent>
#include <QMetaObject>
#include <QMouseEvent>
#include <QPixmap>
#include <QQuickWindow>
#include <QSGSimpleRectNode>
#include <QSGSimpleTextureNode>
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

DesktopItem::DesktopItem(QQuickItem* parent) : QQuickItem(parent) {
    setAcceptedMouseButtons(Qt::AllButtons);
    setAcceptHoverEvents(true);
    setFlag(ItemHasContents, true);
    setFlag(ItemAcceptsInputMethod, false);
    setActiveFocusOnTab(true);

    m_gliff = new GliffClient();
    m_gliff->moveToThread(&m_gliffThread);
    connect(&m_gliffThread, &QThread::finished, m_gliff, &QObject::deleteLater);
    m_gliffThread.start();

    m_resizeTimer.setSingleShot(true);
    m_resizeTimer.setInterval(80);
    connect(&m_resizeTimer, &QTimer::timeout, this, &DesktopItem::sendGliffResizeNow);

    m_pointerClock.start();
    m_pointerFlushTimer.setSingleShot(true);
    m_pointerFlushTimer.setInterval(8);
    connect(&m_pointerFlushTimer, &QTimer::timeout, this, &DesktopItem::flushPendingPointerMotion);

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

    connect(m_gliff, &GliffClient::connected, this, [this](quint64 gen, const QString& info) {
        if (gen != m_gliffGen) return;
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
        m_gliffCursorShape = QImage();
        m_gliffCursorHotspot = QPoint();
        applyGliffCursor();
        sendGliffResizeNow();
    }, Qt::QueuedConnection);

    connect(m_gliff, &GliffClient::frameAvailable, this, [this](quint64 gen) {
        if (gen != m_gliffGen) return;
        const QImage img = m_gliff->takeLatestFrame();
        if (img.isNull()) return;
        const bool had = !m_frame.isNull();
        const bool sizeChanged = (img.size() != m_frame.size());
        m_frame = img;
        m_frameDirty = true;
        update();
        if (!had) {
            emit stateChanged();
        }
        if (!had || sizeChanged) {
            updatePointerInFrame();
        }
    }, Qt::QueuedConnection);

    connect(m_gliff, &GliffClient::cursorChanged, this,
            [this](quint64 gen, const QImage& shape, const QPoint& hotspot) {
        if (gen != m_gliffGen) return;
        m_gliffCursorShape = shape;
        m_gliffCursorHotspot = hotspot;
        applyGliffCursor();
    }, Qt::QueuedConnection);

    connect(m_gliff, &GliffClient::failed, this, [this](quint64 gen, const QString& reason) {
        if (gen != m_gliffGen) return;
        m_pressedGliffKeys.clear();
        if (m_gliffUpgradeProbing) {
            m_gliffUpgradeProbing = false;
            scheduleGliffUpgrade();
            return;
        }
        const bool serverMissing = reason.contains(QLatin1String("command not found"), Qt::CaseInsensitive);
        if ((m_allowFallback || serverMissing) && vncAvailable()) {
            startVnc(reason);
        } else {
            scheduleReconnect(reason);
        }
    }, Qt::QueuedConnection);

    connect(&m_vnc, &VncClient::connected, this, [this](const QString& info) {
        m_reconnectTimer.stop();
        m_reconnectAttempts = 0;
        setState(QStringLiteral("vnc"), info);
        scheduleGliffUpgrade();
    });
    connect(&m_vnc, &VncClient::frameReady, this, [this](const QImage& img) {
        if (m_backend == QLatin1String("gliff")) return;
        const bool had = !m_frame.isNull();
        const bool sizeChanged = (img.size() != m_frame.size());
        m_frame = img;
        m_frameDirty = true;
        update();
        if (had != !m_frame.isNull()) {
            emit stateChanged();
        }
        if (!had || sizeChanged) {
            updatePointerInFrame();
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
    m_resizeTimer.stop();
    m_reconnectTimer.stop();
    m_gliffUpgradeTimer.stop();
    m_pointerFlushTimer.stop();
    ++m_gliffGen;
    m_shortcutInhibitor.release();
    m_vnc.stop();
    if (m_gliffThread.isRunning()) {
        QMetaObject::invokeMethod(m_gliff, "stop", Qt::BlockingQueuedConnection);
        m_gliffThread.quit();
        m_gliffThread.wait();
    }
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
        if (m_backend != QLatin1String("gliff")) {
            unsetCursor();
        }
        emit stateChanged();
        syncShortcutInhibit();
    }
}

void DesktopItem::applyGliffCursor() {
    if (m_backend != QLatin1String("gliff") || !m_pointerInFrame) {
        unsetCursor();
        return;
    }
    if (!m_gliffCursorShape.isNull()) {
        setCursor(QCursor(QPixmap::fromImage(m_gliffCursorShape),
                          m_gliffCursorHotspot.x(), m_gliffCursorHotspot.y()));
    } else if (m_gliff && m_gliff->isHeadless()) {
        setCursor(Qt::BlankCursor);
    } else {
        unsetCursor();
    }
}

void DesktopItem::updatePointerInFrame() {
    const bool connected = (m_backend == QLatin1String("gliff") || m_backend == QLatin1String("vnc"));
    const QQuickWindow* win = window();
    const bool inside = connected && hasFrame() && isVisible() && m_hovered
        && win && win->isVisible() && win->isActive()
        && targetRect().contains(m_lastHoverPos);

    if (inside == m_pointerInFrame) {
        syncShortcutInhibit();
        return;
    }

    m_pointerInFrame = inside;
    if (!inside) {
        m_released = false;
        releasePressedKeys();
        unsetCursor();
        if (hasActiveFocus()) {
            setFocus(false);
        }
    } else {
        applyGliffCursor();
        if (!m_released && win) {
            // Focus the VM screen on hover unless the user is typing in a text field
            // (e.g., Agent drawer or a modal dialog).
            QQuickItem* focused = win->activeFocusItem();
            if (!focused || (focused != this && !focused->flags().testFlag(QQuickItem::ItemAcceptsInputMethod))) {
                forceActiveFocus();
            }
        }
    }
    syncShortcutInhibit();
}

void DesktopItem::syncShortcutInhibit() {
    QQuickWindow* win = window();
    const bool connected = (m_backend == QLatin1String("gliff") || m_backend == QLatin1String("vnc"));
    const bool shouldInhibit =
        connected && hasFrame() && isVisible() && m_pointerInFrame && !m_released
        && hasActiveFocus() && win && win->isVisible() && win->isActive();
    const bool captured = m_shortcutInhibitor.setInhibited(win, shouldInhibit);
    if (m_shortcutsCaptured != captured) {
        m_shortcutsCaptured = captured;
        emit shortcutsCapturedChanged();
    }
}

void DesktopItem::sendGliffResizeNow() {
    if ((m_backend == QLatin1String("gliff") || m_backend == QLatin1String("connecting")) &&
        m_gliff && m_gliff->isConnected() && width() >= 320 && height() >= 240) {
        const qreal dpr = window() ? window()->effectiveDevicePixelRatio() : 1.0;
        const int w = static_cast<int>(std::round(width() * dpr));
        const int h = static_cast<int>(std::round(height() * dpr));
        QMetaObject::invokeMethod(m_gliff, "sendResize", Qt::QueuedConnection,
                                  Q_ARG(int, w), Q_ARG(int, h), Q_ARG(float, static_cast<float>(dpr)));
    }
}

void DesktopItem::queueGliffPointerMotion(double x, double y, bool immediate) {
    if (!m_gliff) return;
    if (immediate || m_pointerClock.elapsed() >= 8) {
        m_pointerFlushTimer.stop();
        m_hasPendingPointer = false;
        m_pointerClock.restart();
        QMetaObject::invokeMethod(m_gliff, "sendPointerMotion", Qt::QueuedConnection,
                                  Q_ARG(double, x), Q_ARG(double, y));
    } else {
        m_pendingPointerX = x;
        m_pendingPointerY = y;
        m_hasPendingPointer = true;
        if (!m_pointerFlushTimer.isActive()) {
            m_pointerFlushTimer.start();
        }
    }
}

void DesktopItem::flushPendingPointerMotion() {
    if (!m_hasPendingPointer || !m_gliff || m_backend != QLatin1String("gliff")) {
        m_hasPendingPointer = false;
        return;
    }
    m_pointerFlushTimer.stop();
    m_hasPendingPointer = false;
    m_pointerClock.restart();
    QMetaObject::invokeMethod(m_gliff, "sendPointerMotion", Qt::QueuedConnection,
                              Q_ARG(double, m_pendingPointerX), Q_ARG(double, m_pendingPointerY));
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
    m_allowFallback = spec.value(QStringLiteral("allowVncFallback"), false).toBool();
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
    m_pointerFlushTimer.stop();
    m_hasPendingPointer = false;
    m_reconnectAttempts = 0;
    m_gliffUpgradeProbing = false;
    m_gliffUpgradeAttempts = 0;
    releasePressedKeys();
    ++m_gliffGen;
    if (m_gliff) {
        QMetaObject::invokeMethod(m_gliff, "stop", Qt::QueuedConnection);
    }
    m_vnc.stop();
    m_frame = QImage();
    m_frameDirty = true;
    m_pointerInFrame = false;
    m_released = false;
    m_gliffCursorShape = QImage();
    m_gliffCursorHotspot = QPoint();
    unsetCursor();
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
    m_resizeTimer.stop();
    m_reconnectTimer.stop();
    m_gliffUpgradeTimer.stop();
    m_pointerFlushTimer.stop();
    m_hasPendingPointer = false;
    m_reconnectAttempts = 0;
    m_gliffUpgradeProbing = false;
    m_gliffUpgradeAttempts = 0;
    releasePressedKeys();
    if (mode == QLatin1String("gliff") && gliffAvailable()) {
        ++m_gliffGen;
        if (m_gliff) QMetaObject::invokeMethod(m_gliff, "stop", Qt::QueuedConnection);
        m_vnc.stop();
        m_frame = QImage();
        m_frameDirty = true;
        m_allowFallback = false;
        m_pinnedBackend = QStringLiteral("gliff");
        startGliff();
    } else if (mode == QLatin1String("vnc") && vncAvailable()) {
        ++m_gliffGen;
        if (m_gliff) QMetaObject::invokeMethod(m_gliff, "stop", Qt::QueuedConnection);
        m_vnc.stop();
        m_frame = QImage();
        m_frameDirty = true;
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
    constexpr int kMaxAutoRetries = 25;
    static constexpr int kBackoffMs[] = {1000, 1500, 2000, 2000, 2500};

    if (!m_spec.isEmpty() && (gliffAvailable() || vncAvailable()) && m_reconnectAttempts < kMaxAutoRetries) {
        const int idx = std::min(m_reconnectAttempts, static_cast<int>(std::size(kBackoffMs)) - 1);
        const int delayMs = kBackoffMs[idx];
        ++m_reconnectAttempts;
        m_frame = QImage();
        m_frameDirty = true;
        unsetCursor();
        update();
        setState(QStringLiteral("connecting"),
                 QStringLiteral("Reconnecting to screen (%1/%2)…").arg(m_reconnectAttempts).arg(kMaxAutoRetries));
        m_reconnectTimer.start(delayMs);
        return;
    }

    m_frame = QImage();
    m_frameDirty = true;
    unsetCursor();
    update();
    setState(QStringLiteral("error"), reason);
}

void DesktopItem::releasePressedKeys() {
    if (m_gliff && m_gliff->isConnected()) {
        for (const uint32_t code : m_pressedGliffKeys) {
            QMetaObject::invokeMethod(m_gliff, "sendKey", Qt::QueuedConnection,
                                      Q_ARG(quint32, code), Q_ARG(bool, false));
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
    const quint64 gen = ++m_gliffGen;
    QMetaObject::invokeMethod(m_gliff, "start", Qt::QueuedConnection,
                              Q_ARG(quint64, gen),
                              Q_ARG(QString, m_gliffProgram),
                              Q_ARG(QStringList, m_gliffArgs),
                              Q_ARG(int, w),
                              Q_ARG(int, h),
                              Q_ARG(float, static_cast<float>(dpr)));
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
    if (m_backend == QLatin1String("gliff") && m_gliff) {
        *outX = nx * m_gliff->logicalWidth();
        *outY = ny * m_gliff->logicalHeight();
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

QSGNode* DesktopItem::updatePaintNode(QSGNode* oldNode, UpdatePaintNodeData*) {
    auto* bgNode = static_cast<QSGSimpleRectNode*>(oldNode);
    if (!bgNode) {
        bgNode = new QSGSimpleRectNode();
    }
    bgNode->setRect(boundingRect());
    bgNode->setColor(m_bg);

    auto* texNode = static_cast<QSGSimpleTextureNode*>(bgNode->firstChild());
    if (m_frame.isNull()) {
        if (texNode) {
            bgNode->removeChildNode(texNode);
            delete texNode;
        }
        m_frameDirty = false;
        return bgNode;
    }

    if (!texNode) {
        texNode = new QSGSimpleTextureNode();
        texNode->setOwnsTexture(true);
        bgNode->appendChildNode(texNode);
        m_frameDirty = true;
    }

    if ((m_frameDirty || !texNode->texture()) && window()) {
        QSGTexture* tex = window()->createTextureFromImage(m_frame, QQuickWindow::TextureIsOpaque);
        if (tex) {
            texNode->setTexture(tex);
        }
        m_frameDirty = false;
    }

    const QRectF dst = targetRect();
    const qreal dpr = window() ? window()->effectiveDevicePixelRatio() : 1.0;
    const qreal physW = dst.width() * dpr;
    const qreal physH = dst.height() * dpr;
    const qreal multX = physW / m_frame.width();
    const qreal multY = physH / m_frame.height();
    const bool exactIntegerScale =
        multX >= 0.99 && multY >= 0.99 &&
        std::abs(physW - std::round(multX) * m_frame.width()) < 0.5 &&
        std::abs(physH - std::round(multY) * m_frame.height()) < 0.5;
    texNode->setFiltering(exactIntegerScale ? QSGTexture::Nearest : QSGTexture::Linear);
    texNode->setRect(dst);
    return bgNode;
}

void DesktopItem::geometryChange(const QRectF& newGeometry, const QRectF& oldGeometry) {
    QQuickItem::geometryChange(newGeometry, oldGeometry);
    if (newGeometry.size() != oldGeometry.size()) {
        if ((m_backend == QLatin1String("gliff") || m_backend == QLatin1String("connecting")) &&
            m_gliff && m_gliff->isConnected()) {
            m_resizeTimer.start();
        }
        updatePointerInFrame();
        update();
    }
}

void DesktopItem::hoverEnterEvent(QHoverEvent* ev) {
    m_hovered = true;
    m_lastHoverPos = ev->position();
    updatePointerInFrame();
    if (!m_pointerInFrame) return;
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff")) {
        queueGliffPointerMotion(x, y);
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), 0);
    }
}

void DesktopItem::hoverMoveEvent(QHoverEvent* ev) {
    m_hovered = true;
    m_lastHoverPos = ev->position();
    updatePointerInFrame();
    if (!m_pointerInFrame) return;
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff")) {
        queueGliffPointerMotion(x, y);
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), 0);
    }
}

void DesktopItem::hoverLeaveEvent(QHoverEvent*) {
    m_hovered = false;
    updatePointerInFrame();
}

void DesktopItem::mouseMoveEvent(QMouseEvent* ev) {
    m_hovered = true;
    m_lastHoverPos = ev->position();
    updatePointerInFrame();
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff")) {
        queueGliffPointerMotion(x, y);
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), qtButtonsToVncMask(ev->buttons()));
    }
}

void DesktopItem::mousePressEvent(QMouseEvent* ev) {
    m_hovered = true;
    m_lastHoverPos = ev->position();
    if (!targetRect().contains(ev->position())) {
        updatePointerInFrame();
        ev->ignore();
        return;
    }
    m_released = false;
    forceActiveFocus();
    updatePointerInFrame();
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff") && m_gliff) {
        queueGliffPointerMotion(x, y, /*immediate=*/true);
        const uint32_t btn = qtButtonToLinux(ev->button());
        if (btn != 0) {
            QMetaObject::invokeMethod(m_gliff, "sendPointerButton", Qt::QueuedConnection,
                                      Q_ARG(quint32, btn), Q_ARG(bool, true));
        }
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), qtButtonsToVncMask(ev->buttons()));
    }
    ev->accept();
}

void DesktopItem::mouseReleaseEvent(QMouseEvent* ev) {
    double x = 0, y = 0;
    if (!mapPoint(ev->position(), &x, &y)) return;
    if (m_backend == QLatin1String("gliff") && m_gliff) {
        queueGliffPointerMotion(x, y, /*immediate=*/true);
        const uint32_t btn = qtButtonToLinux(ev->button());
        if (btn != 0) {
            QMetaObject::invokeMethod(m_gliff, "sendPointerButton", Qt::QueuedConnection,
                                      Q_ARG(quint32, btn), Q_ARG(bool, false));
        }
    } else if (m_backend == QLatin1String("vnc")) {
        m_vnc.sendPointerEvent(static_cast<int>(x), static_cast<int>(y), qtButtonsToVncMask(ev->buttons()));
    }
    ev->accept();
}

void DesktopItem::wheelEvent(QWheelEvent* ev) {
    if (!targetRect().contains(ev->position())) {
        ev->ignore();
        return;
    }
    const QPoint angle = ev->angleDelta();
    if (m_backend == QLatin1String("gliff") && m_gliff) {
        flushPendingPointerMotion();
        if (angle.y() != 0) {
            const int steps = -angle.y() / 120;
            QMetaObject::invokeMethod(m_gliff, "sendPointerAxis", Qt::QueuedConnection,
                                      Q_ARG(int, 0), Q_ARG(double, -angle.y() / 8.0),
                                      Q_ARG(bool, steps != 0), Q_ARG(qint32, steps), Q_ARG(bool, false));
        }
        if (angle.x() != 0) {
            const int steps = -angle.x() / 120;
            QMetaObject::invokeMethod(m_gliff, "sendPointerAxis", Qt::QueuedConnection,
                                      Q_ARG(int, 1), Q_ARG(double, -angle.x() / 8.0),
                                      Q_ARG(bool, steps != 0), Q_ARG(qint32, steps), Q_ARG(bool, false));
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
    if (m_pointerInFrame && !m_released &&
        (ev->type() == QEvent::KeyPress || ev->type() == QEvent::KeyRelease) &&
        (m_backend == QLatin1String("gliff") || m_backend == QLatin1String("vnc"))) {
        auto* ke = static_cast<QKeyEvent*>(ev);
        if (ke->key() == Qt::Key_Tab || ke->key() == Qt::Key_Backtab) {
            if (ev->type() == QEvent::KeyPress) keyPressEvent(ke);
            else keyReleaseEvent(ke);
            return ke->isAccepted();
        }
    }
    return QQuickItem::event(ev);
}

void DesktopItem::itemChange(ItemChange change, const ItemChangeData& value) {
    QQuickItem::itemChange(change, value);
    if (change == ItemVisibleHasChanged) {
        if (!value.boolValue) {
            m_hovered = false;
            releasePressedKeys();
        }
        updatePointerInFrame();
    } else if (change == ItemSceneChange) {
        disconnect(m_windowActiveConn);
        disconnect(m_windowVisibleConn);
        if (QQuickWindow* win = value.window) {
            m_windowActiveConn = connect(win, &QWindow::activeChanged, this, [this]() {
                if (!window() || !window()->isActive()) {
                    releasePressedKeys();
                }
                updatePointerInFrame();
            });
            m_windowVisibleConn = connect(win, &QWindow::visibleChanged, this, [this]() {
                if (!window() || !window()->isVisible()) {
                    m_hovered = false;
                    releasePressedKeys();
                }
                updatePointerInFrame();
            });
        }
        updatePointerInFrame();
    }
}

void DesktopItem::keyPressEvent(QKeyEvent* ev) {
    if (!m_pointerInFrame || m_released) {
        ev->ignore();
        return;
    }

    // Shift+Escape releases keyboard/shortcut capture back to the host (matching gliff).
    const Qt::KeyboardModifiers modMask =
        Qt::ShiftModifier | Qt::ControlModifier | Qt::AltModifier | Qt::MetaModifier;
    if (ev->key() == Qt::Key_Escape && (ev->modifiers() & modMask) == Qt::ShiftModifier) {
        if (!ev->isAutoRepeat()) {
            m_released = true;
            releasePressedKeys();
            setFocus(false);
            syncShortcutInhibit();
            emit shortcutsReleased();
        }
        ev->accept();
        return;
    }

    if (m_backend == QLatin1String("gliff") && m_gliff) {
        if (ev->isAutoRepeat() && !m_gliff->supportsClientRepeat()) {
            ev->accept();
            return;
        }
        const uint32_t code = qtKeyToEvdev(ev);
        if (code != 0) {
            m_pressedGliffKeys.insert(code);
            QMetaObject::invokeMethod(m_gliff, "sendKey", Qt::QueuedConnection,
                                      Q_ARG(quint32, code), Q_ARG(bool, true));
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
    if (!m_pointerInFrame || m_released) {
        ev->ignore();
        return;
    }
    if (m_backend == QLatin1String("gliff") && m_gliff) {
        if (ev->isAutoRepeat()) {
            ev->accept();
            return;
        }
        const uint32_t code = qtKeyToEvdev(ev);
        if (code != 0) {
            m_pressedGliffKeys.remove(code);
            QMetaObject::invokeMethod(m_gliff, "sendKey", Qt::QueuedConnection,
                                      Q_ARG(quint32, code), Q_ARG(bool, false));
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
    QQuickItem::focusInEvent(ev);
    syncShortcutInhibit();
}

void DesktopItem::focusOutEvent(QFocusEvent* ev) {
    releasePressedKeys();
    QQuickItem::focusOutEvent(ev);
    syncShortcutInhibit();
}

} // namespace omamox
