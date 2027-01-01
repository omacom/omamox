#pragma once

#include <QByteArray>
#include <QImage>
#include <QObject>
#include <QPoint>
#include <QProcess>
#include <QString>
#include <QStringList>
#include <QTimer>

#include <cstdint>

struct AVCodecContext;
struct AVFrame;
struct AVPacket;
struct SwsContext;

namespace omamox {

class GliffClient : public QObject {
    Q_OBJECT

public:
    explicit GliffClient(QObject* parent = nullptr);
    ~GliffClient() override;

    void start(const QString& program, const QStringList& args, int width, int height, float scale);
    void stop();
    bool isConnected() const { return m_connected; }
    bool isActive() const { return m_proc != nullptr; }
    bool isHeadless() const { return m_headless; }

    void sendResize(int width, int height, float scale);
    void sendKey(uint32_t evdevKeycode, bool pressed);
    void sendPointerMotion(double logicalX, double logicalY);
    void sendPointerButton(uint32_t linuxButton, bool pressed);
    void sendPointerAxis(int axis, double value, bool hasDiscrete, int32_t discrete, bool stop);

    int streamWidth() const { return m_streamWidth; }
    int streamHeight() const { return m_streamHeight; }
    double logicalWidth() const;
    double logicalHeight() const;

signals:
    void connected(const QString& info);
    void frameReady(const QImage& image);
    void cursorChanged(const QImage& shape, const QPoint& hotspot);
    void failed(const QString& reason);

private:
    void onReadyRead();
    void onFinished(int exitCode, QProcess::ExitStatus exitStatus);
    void handleMessage(const QByteArray& cborBody, const QByteArray& payload);
    void handleStreamConfig(const class QCborArray& fields);
    void handleVideoFrame(const class QCborArray& fields, const QByteArray& payload);
    void handleCursorShape(const class QCborArray& fields, const QByteArray& payload);

    bool initH264Decoder(const QByteArray& extradata);
    void destroyDecoder();
    bool decodeH264Frame(const QByteArray& bitstream, QImage* outImage);

    void sendFrame(const QByteArray& cborBody, const QByteArray& payload = {});
    void sendHello();
    void sendPong(uint64_t t);
    void sendFrameAck(uint64_t frameId);
    void sendBye();

    QProcess* m_proc = nullptr;
    QTimer m_connectTimer;
    QByteArray m_readBuf;
    bool m_connected = false;
    bool m_headless = false;
    bool m_stopping = false;
    bool m_gotFirstFrame = false;

    int m_reqWidth = 1280;
    int m_reqHeight = 800;
    float m_reqScale = 1.0f;

    int m_codec = 1; // 0=RawBgra, 1=H264
    int m_streamWidth = 0;
    int m_streamHeight = 0;
    int m_reportedWidth = 0;
    int m_reportedHeight = 0;
    uint32_t m_scaleMilli = 1000;
    QString m_outputName;
    QByteArray m_pendingExtradata;

    AVCodecContext* m_avCtx = nullptr;
    AVFrame* m_avFrame = nullptr;
    AVPacket* m_avPkt = nullptr;
    SwsContext* m_swsCtx = nullptr;
    int m_swsSrcW = 0;
    int m_swsSrcH = 0;
    int m_swsSrcFmt = -1;
};

} // namespace omamox
