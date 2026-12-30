#pragma once

#include <QByteArray>
#include <QImage>
#include <QList>
#include <QLocalSocket>
#include <QObject>
#include <QSslSocket>
#include <QString>
#include <QTcpSocket>
#include <QTimer>

#include <cstdint>

#include <utility>

namespace omamox {

class VncClient : public QObject {
    Q_OBJECT

public:
    explicit VncClient(QObject* parent = nullptr);
    ~VncClient() override;

    void startLocal(const QString& unixSocketPath);
    void startWebSocket(const QString& wsUrl, const QString& bearerToken);
    void stop();

    bool isConnected() const { return m_state == State::Running; }
    bool isActive() const { return m_state != State::Idle; }
    int fbWidth() const { return m_fb.width(); }
    int fbHeight() const { return m_fb.height(); }

    void sendPointerEvent(int x, int y, uint8_t buttonMask);
    void sendKeyEvent(uint32_t keysym, bool pressed);
    void sendClientCutText(const QString& text);
    void sendTextAsKeys(const QString& text);

    // Pure helpers exposed for unit testing
    static void copyRawBgrxToRgb32(const uchar* src, uchar* dst, int pixelCount);
    static uint32_t unicodeToX11Keysym(char32_t cp);
    static bool needsShift(char32_t cp);

signals:
    void connected(const QString& info);
    void frameReady(const QImage& image);
    void failed(const QString& reason);

private:
    enum class State {
        Idle,
        WsHandshake,
        RfbVersion,
        RfbSecurity,
        RfbSecurityResult,
        RfbServerInit,
        Running,
    };

    void onTransportConnected();
    void onTransportReadyRead();
    void onTransportError(const QString& err);
    void feedRfbBytes(const QByteArray& bytes);
    void processRfb();
    void processWebSocketFrames();
    void writeRfb(const QByteArray& raw);
    void sendSetPixelFormatAndEncodings();
    void sendFramebufferUpdateRequest(bool incremental);
    void failAndStop(const QString& reason);
    void writeKeyEvent(uint32_t keysym, bool pressed);
    void sendNextKey();

    State m_state = State::Idle;
    bool m_useWs = false;
    QString m_wsPath;
    QString m_wsHostHeader;
    QString m_wsToken;

    QLocalSocket* m_local = nullptr;
    QTcpSocket* m_tcp = nullptr;
    QTimer m_connectTimer;
    QTimer m_keyTimer;
    QList<std::pair<uint32_t, bool>> m_pendingKeys;

    QByteArray m_wsBuf;
    QByteArray m_rfbBuf;

    QImage m_fb;
    bool m_firstFrameSent = false;

    // Incremental framebuffer update parser state
    bool m_inFbUpdate = false;
    uint16_t m_rectsRemaining = 0;
};

} // namespace omamox
