#pragma once

#include "gliff_client.h"
#include "vnc_client.h"
#include "wayland_shortcut_inhibitor.h"

#include <QColor>
#include <QElapsedTimer>
#include <QImage>
#include <QMetaObject>
#include <QPoint>
#include <QQuickItem>
#include <QRectF>
#include <QSet>
#include <QString>
#include <QThread>
#include <QTimer>
#include <QVariantMap>

namespace omamox {

class DesktopItem : public QQuickItem {
    Q_OBJECT
    Q_PROPERTY(QColor backgroundColor READ backgroundColor WRITE setBackgroundColor NOTIFY appearanceChanged)
    Q_PROPERTY(QString backend READ backend NOTIFY stateChanged)
    Q_PROPERTY(QString statusText READ statusText NOTIFY stateChanged)
    Q_PROPERTY(bool hasFrame READ hasFrame NOTIFY stateChanged)
    Q_PROPERTY(bool gliffAvailable READ gliffAvailable NOTIFY stateChanged)
    Q_PROPERTY(bool vncAvailable READ vncAvailable NOTIFY stateChanged)
    Q_PROPERTY(bool shortcutsCaptured READ shortcutsCaptured NOTIFY shortcutsCapturedChanged)

public:
    explicit DesktopItem(QQuickItem* parent = nullptr);
    ~DesktopItem() override;

    QColor backgroundColor() const { return m_bg; }
    void setBackgroundColor(const QColor& c);

    QString backend() const { return m_backend; }
    QString statusText() const { return m_statusText; }
    bool hasFrame() const { return !m_frame.isNull(); }
    bool gliffAvailable() const { return !m_gliffProgram.isEmpty(); }
    bool vncAvailable() const { return !m_vncLocalSocket.isEmpty() || !m_vncWsUrl.isEmpty(); }
    bool shortcutsCaptured() const { return m_shortcutsCaptured; }

    Q_INVOKABLE void start(const QVariantMap& spec);
    Q_INVOKABLE void stop();
    Q_INVOKABLE void reconnect();
    Q_INVOKABLE void switchBackend(const QString& mode);
    Q_INVOKABLE void pasteClipboard();

signals:
    void appearanceChanged();
    void stateChanged();
    void shortcutsCapturedChanged();
    void shortcutsReleased();

protected:
    QSGNode* updatePaintNode(QSGNode* oldNode, UpdatePaintNodeData*) override;
    bool event(QEvent* ev) override;
    void itemChange(ItemChange change, const ItemChangeData& value) override;
    void geometryChange(const QRectF& newGeometry, const QRectF& oldGeometry) override;
    void hoverEnterEvent(QHoverEvent* ev) override;
    void hoverMoveEvent(QHoverEvent* ev) override;
    void hoverLeaveEvent(QHoverEvent* ev) override;
    void mouseMoveEvent(QMouseEvent* ev) override;
    void mousePressEvent(QMouseEvent* ev) override;
    void mouseReleaseEvent(QMouseEvent* ev) override;
    void wheelEvent(QWheelEvent* ev) override;
    void keyPressEvent(QKeyEvent* ev) override;
    void keyReleaseEvent(QKeyEvent* ev) override;
    void focusInEvent(QFocusEvent* ev) override;
    void focusOutEvent(QFocusEvent* ev) override;

private:
    void syncShortcutInhibit();
    void updatePointerInFrame();
    void applyGliffCursor();
    void sendGliffResizeNow();
    void queueGliffPointerMotion(double x, double y, bool immediate = false);
    void flushPendingPointerMotion();
    void startGliff(bool silentUpgrade = false);
    void startVnc(const QString& fallbackReason = QString());
    void scheduleGliffUpgrade();
    void scheduleReconnect(const QString& reason);
    void releasePressedKeys();
    void setState(const QString& backend, const QString& status);
    QRectF targetRect() const;
    bool mapPoint(const QPointF& itemPos, double* outX, double* outY) const;
    uint8_t qtButtonsToVncMask(Qt::MouseButtons buttons) const;

    QThread m_gliffThread;
    GliffClient* m_gliff = nullptr; // owned by m_gliffThread
    quint64 m_gliffGen = 0;

    VncClient m_vnc;
    WaylandShortcutInhibitor m_shortcutInhibitor;
    QMetaObject::Connection m_windowActiveConn;
    QMetaObject::Connection m_windowVisibleConn;
    bool m_shortcutsCaptured = false;
    bool m_hovered = false;
    bool m_pointerInFrame = false;
    bool m_released = false;
    QPointF m_lastHoverPos;
    QImage m_gliffCursorShape;
    QPoint m_gliffCursorHotspot;
    QTimer m_resizeTimer;
    QTimer m_reconnectTimer;
    QTimer m_gliffUpgradeTimer;
    QTimer m_pointerFlushTimer;
    QElapsedTimer m_pointerClock;
    bool m_hasPendingPointer = false;
    double m_pendingPointerX = 0.0;
    double m_pendingPointerY = 0.0;

    QColor m_bg{QStringLiteral("#1a1b26")};
    QImage m_frame;
    bool m_frameDirty = false;

    QVariantMap m_spec;
    QString m_gliffProgram;
    QStringList m_gliffArgs;
    QString m_vncLocalSocket;
    QString m_vncWsUrl;
    QString m_vncToken;
    bool m_preferVnc = false;
    bool m_allowFallback = true;
    int m_reconnectAttempts = 0;
    bool m_gliffUpgradeProbing = false;
    int m_gliffUpgradeAttempts = 0;
    QString m_pinnedBackend;
    QSet<uint32_t> m_pressedGliffKeys;
    QSet<uint32_t> m_pressedVncKeys;

    QString m_backend = QStringLiteral("idle");
    QString m_statusText;
};

} // namespace omamox
