#pragma once

#include <QByteArray>
#include <QImage>
#include <QMutex>
#include <QObject>
#include <QPoint>
#include <QProcess>
#include <QString>
#include <QStringList>
#include <QTimer>

#include <atomic>
#include <cstdint>

struct AVCodecContext;
struct AVFrame;
struct AVPacket;
struct SwsContext;

namespace omamox {

// Gliff remote-desktop protocol client designed to live on a dedicated worker QThread.
// Parses frames zero-copy from the SSH pipe, decodes H.264 with zero-delay slice
// threading, and hands off only the freshest decoded frame to the GUI thread.
class GliffClient : public QObject {
    Q_OBJECT

public:
    explicit GliffClient(QObject* parent = nullptr);
    ~GliffClient() override;

    // Thread-safe lock-free state accessors for the GUI thread.
    bool isConnected() const { return m_connected.load(std::memory_order_acquire); }
    bool isHeadless() const { return m_headless.load(std::memory_order_acquire); }
    bool supportsClientRepeat() const { return m_clientRepeat.load(std::memory_order_acquire); }
    double logicalWidth() const { return m_logicalW.load(std::memory_order_acquire); }
    double logicalHeight() const { return m_logicalH.load(std::memory_order_acquire); }

    // Retrieves the most recently decoded frame (latest-frame-wins handoff).
    QImage takeLatestFrame();

public slots:
    void start(quint64 gen, const QString& program, const QStringList& args, int width, int height, float scale);
    void stop();
    void sendResize(int width, int height, float scale);
    void sendKey(quint32 evdevKeycode, bool pressed);
    void sendPointerMotion(double logicalX, double logicalY);
    void sendPointerButton(quint32 linuxButton, bool pressed);
    void sendPointerAxis(int axis, double value, bool hasDiscrete, qint32 discrete, bool stop);

signals:
    void connected(quint64 gen, const QString& info);
    void frameAvailable(quint64 gen);
    void cursorChanged(quint64 gen, const QImage& shape, const QPoint& hotspot);
    void failed(quint64 gen, const QString& reason);

private:
    void onReadyRead();
    void onFinished(int exitCode, QProcess::ExitStatus exitStatus);
    void handleMessage(const QByteArray& cborBody, const QByteArray& payload, bool* decodedH264);
    void handleStreamConfig(const class QCborArray& fields);
    void handleVideoFrame(const class QCborArray& fields, const QByteArray& payload, bool* decodedH264);
    void handleCursorShape(const class QCborArray& fields, const QByteArray& payload);

    bool initH264Decoder(const QByteArray& extradata);
    void destroyDecoder();
    bool decodeH264Packet(const QByteArray& bitstream);
    bool convertCurrentAvFrame(QImage* outImage);
    void publishFrame(const QImage& img);
    void updateLogicalSize();

    void sendFrame(const QByteArray& cborBody, const QByteArray& payload = {});
    void sendHello();
    void sendPong(quint64 t);
    void sendFrameAck(quint64 frameId);
    void sendRequestKeyframe();
    void sendBye();

    QProcess* m_proc = nullptr;
    QTimer m_connectTimer;
    QByteArray m_readBuf;
    qsizetype m_readPos = 0;

    quint64 m_gen = 0;
    std::atomic<bool> m_connected{false};
    std::atomic<bool> m_headless{false};
    std::atomic<bool> m_clientRepeat{false};
    std::atomic<double> m_logicalW{1280.0};
    std::atomic<double> m_logicalH{800.0};

    bool m_stopping = false;
    bool m_gotFirstFrame = false;

    int m_reqWidth = 1280;
    int m_reqHeight = 800;
    float m_reqScale = 1.0f;
    int m_sentResizeW = 0;
    int m_sentResizeH = 0;
    float m_sentResizeScale = 0.0f;

    int m_codec = 1; // 0=RawBgra, 1=H264
    int m_serverPipeline = -1; // -1=unknown, 0=Gpu, 1=Cpu
    bool m_sawStreamConfig = false;
    int m_streamWidth = 0;
    int m_streamHeight = 0;
    int m_decoderCodec = -1;
    int m_decoderWidth = 0;
    int m_decoderHeight = 0;
    int m_reportedWidth = 0;
    int m_reportedHeight = 0;
    uint32_t m_scaleMilli = 1000;
    QString m_outputName;
    QByteArray m_pendingExtradata;

    AVCodecContext* m_avCtx = nullptr;
    AVFrame* m_avFrame = nullptr;
    AVFrame* m_decodedFrame = nullptr;
    AVPacket* m_avPkt = nullptr;
    SwsContext* m_swsCtx = nullptr;
    int m_swsSrcW = 0;
    int m_swsSrcH = 0;
    int m_swsSrcFmt = -1;
    int m_swsSrcCs = -1;
    int m_swsSrcRange = -1;

    // 3-slot ring buffer so one slot is always detached (zero malloc per frame).
    QImage m_frameRing[3];
    int m_frameRingIdx = 0;

    QMutex m_latestFrameMu;
    QImage m_latestFrame;
    std::atomic<bool> m_frameNotified{false};
};

} // namespace omamox
