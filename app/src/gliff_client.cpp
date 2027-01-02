#include "gliff_client.h"

#include <QCborArray>
#include <QCborStreamWriter>
#include <QCborValue>
#include <QDateTime>
#include <QMutexLocker>
#include <QThread>
#include <QtEndian>

extern "C" {
#include <libavcodec/avcodec.h>
#include <libavutil/imgutils.h>
#include <libswscale/swscale.h>
}

#include <algorithm>
#include <cmath>
#include <cstring>

namespace omamox {

namespace {

constexpr uint32_t kMaxBodyLen = 1u << 20;
constexpr uint32_t kMaxPayloadLen = 128u << 20;
constexpr uint16_t kProtocolVersion = 1;

// Rejects empty, fully transparent, or uniform flat-color cursor buffers (such as
// the solid-black square Hyprland sends when it has no cursor image to share).
bool hasVisibleCursorShape(const uchar* argb, qsizetype len) {
    if (len < 4) return false;
    const uchar* first = argb;
    bool opaque = first[3] != 0;
    bool uniform = true;
    for (qsizetype i = 4; i + 4 <= len; i += 4) {
        const uchar* px = argb + i;
        if (px[3] != 0) opaque = true;
        if (uniform && std::memcmp(px, first, 4) != 0) uniform = false;
        if (opaque && !uniform) return true;
    }
    return false;
}

} // namespace

GliffClient::GliffClient(QObject* parent) : QObject(parent), m_connectTimer(this) {
    m_connectTimer.setSingleShot(true);
    m_connectTimer.setInterval(6000);
    connect(&m_connectTimer, &QTimer::timeout, this, [this]() {
        if (!m_gotFirstFrame && m_proc) {
            const quint64 gen = m_gen;
            const QString err = m_connected.load(std::memory_order_acquire)
                ? QStringLiteral("Timed out waiting for first frame")
                : QStringLiteral("Screen server unavailable");
            stop();
            emit failed(gen, err);
        }
    });
}

GliffClient::~GliffClient() {
    stop();
    destroyDecoder();
}

QImage GliffClient::takeLatestFrame() {
    m_frameNotified.store(false, std::memory_order_release);
    QMutexLocker lock(&m_latestFrameMu);
    return m_latestFrame;
}

void GliffClient::updateLogicalSize() {
    const double s = std::max(0.1, m_scaleMilli / 1000.0);
    const double lw = m_streamWidth > 0 ? (m_streamWidth / s) : static_cast<double>(m_reqWidth);
    const double lh = m_streamHeight > 0 ? (m_streamHeight / s) : static_cast<double>(m_reqHeight);
    m_logicalW.store(lw, std::memory_order_release);
    m_logicalH.store(lh, std::memory_order_release);
}

void GliffClient::start(quint64 gen, const QString& program, const QStringList& args, int width, int height, float scale) {
    stop();
    destroyDecoder();

    m_gen = gen;
    m_reqWidth = std::max(320, width & ~1);
    m_reqHeight = std::max(240, height & ~1);
    m_reqScale = std::max(1.0f, scale);
    m_sentResizeW = 0;
    m_sentResizeH = 0;
    m_sentResizeScale = 0.0f;

    m_readBuf.clear();
    m_readPos = 0;
    m_connected.store(false, std::memory_order_release);
    m_headless.store(false, std::memory_order_release);
    m_clientRepeat.store(false, std::memory_order_release);
    m_stopping = false;
    m_gotFirstFrame = false;
    m_serverPipeline = -1;
    m_sawStreamConfig = false;
    m_streamWidth = 0;
    m_streamHeight = 0;
    m_reportedWidth = 0;
    m_reportedHeight = 0;
    m_scaleMilli = static_cast<uint32_t>(std::max<int>(100, static_cast<int>(std::lround(m_reqScale * 1000.0f))));
    m_outputName.clear();
    m_pendingExtradata.clear();
    m_frameNotified.store(false, std::memory_order_release);
    {
        QMutexLocker lock(&m_latestFrameMu);
        m_latestFrame = QImage();
    }
    updateLogicalSize();

    m_proc = new QProcess(this);
    m_proc->setProcessChannelMode(QProcess::SeparateChannels);
    connect(m_proc, &QProcess::readyReadStandardOutput, this, &GliffClient::onReadyRead);
    connect(m_proc, &QProcess::finished, this, &GliffClient::onFinished);
    connect(m_proc, &QProcess::errorOccurred, this, [this](QProcess::ProcessError) {
        if (m_stopping) return;
        const quint64 gen = m_gen;
        const QString msg = m_proc ? m_proc->errorString() : QStringLiteral("Process error");
        stop();
        emit failed(gen, msg);
    });

    m_proc->start(program, args);
    if (!m_proc->waitForStarted(2000)) {
        const quint64 gen = m_gen;
        const QString msg = m_proc->errorString();
        stop();
        emit failed(gen, QStringLiteral("Failed to launch SSH: %1").arg(msg));
        return;
    }

    sendHello();
    m_connectTimer.start();
}

void GliffClient::stop() {
    m_connectTimer.stop();
    if (!m_proc) return;
    m_stopping = true;
    if (m_proc->state() == QProcess::Running) {
        sendBye();
        m_proc->closeWriteChannel();
        if (!m_proc->waitForFinished(150)) {
            m_proc->terminate();
            if (!m_proc->waitForFinished(150)) {
                m_proc->kill();
                m_proc->waitForFinished(100);
            }
        }
    }
    m_proc->disconnect(this);
    m_proc->deleteLater();
    m_proc = nullptr;
    m_connected.store(false, std::memory_order_release);
    m_headless.store(false, std::memory_order_release);
    m_clientRepeat.store(false, std::memory_order_release);
    m_readBuf.clear();
    m_readPos = 0;
}

void GliffClient::sendFrame(const QByteArray& cborBody, const QByteArray& payload) {
    if (!m_proc || m_proc->state() != QProcess::Running) return;
    const qsizetype total = 8 + cborBody.size() + payload.size();
    QByteArray pkt;
    pkt.resize(total);
    const uint32_t bodyLenLe = qToLittleEndian(static_cast<uint32_t>(cborBody.size()));
    const uint32_t payloadLenLe = qToLittleEndian(static_cast<uint32_t>(payload.size()));
    std::memcpy(pkt.data(), &bodyLenLe, 4);
    std::memcpy(pkt.data() + 4, &payloadLenLe, 4);
    if (!cborBody.isEmpty()) {
        std::memcpy(pkt.data() + 8, cborBody.constData(), static_cast<size_t>(cborBody.size()));
    }
    if (!payload.isEmpty()) {
        std::memcpy(pkt.data() + 8 + cborBody.size(), payload.constData(), static_cast<size_t>(payload.size()));
    }
    m_proc->write(pkt);
    if (!m_stopping) {
        m_proc->waitForBytesWritten(0);
    }
}

void GliffClient::sendHello() {
    // ClientMsg::Hello = [0, [version, keymap, [codecs, max_w, max_h, chroma, features]]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(0); // Hello
    w.startArray(3);
    w.append(kProtocolVersion);
    w.append(QString()); // server default keymap
    // ClientCaps
    w.startArray(5);
    w.startArray(1);
    w.append(1); // Codec::H264
    w.endArray();
    w.append(3840);
    w.append(2160);
    w.startArray(1);
    w.append(2); // ChromaMode::Single420
    w.endArray();
    w.startArray(1);
    w.append(QLatin1String("client-repeat"));
    w.endArray();
    w.endArray(); // ClientCaps
    w.endArray(); // Hello fields
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendResize(int width, int height, float scale) {
    m_reqWidth = std::max(320, width & ~1);
    m_reqHeight = std::max(240, height & ~1);
    m_reqScale = std::max(1.0f, scale);
    if (!m_connected.load(std::memory_order_acquire) || !m_sawStreamConfig) return;

    int targetW = m_reqWidth;
    int targetH = m_reqHeight;
    float targetScale = m_reqScale;

    // On software-encoded CPU servers (VMs without VA-API), huge HiDPI sizes
    // like 2500x3200 exceed OpenH264's 3840x2160 cap (causing letterboxing) and
    // peg guest llvmpipe + CPU encoding to ~20 fps. Pick the highest clean
    // HiDPI scale that fits both a ~3.15M pixel budget and OpenH264's 3840x2160
    // bounds while keeping full native HiDPI on GPU-accelerated servers.
    constexpr int64_t kMaxCpuPixels = 3150000LL;
    constexpr int kMaxCpuWidth = 3840;
    constexpr int kMaxCpuHeight = 2160;
    if (m_serverPipeline == 1) {
        const double logW = std::max(320.0, targetW / static_cast<double>(targetScale));
        const double logH = std::max(240.0, targetH / static_cast<double>(targetScale));
        const bool exceeds =
            targetW > kMaxCpuWidth || targetH > kMaxCpuHeight ||
            static_cast<int64_t>(targetW) * targetH > kMaxCpuPixels;
        if (exceeds) {
            const double maxByPixels = std::sqrt(static_cast<double>(kMaxCpuPixels) / (logW * logH));
            const double maxByBounds = std::min(kMaxCpuWidth / logW, kMaxCpuHeight / logH);
            const double maxScale = std::min({static_cast<double>(targetScale), maxByPixels, maxByBounds});
            if (maxScale >= 1.0) {
                static constexpr float kCleanScales[] = {2.0f, 1.75f, 1.5f, 1.25f, 1.0f};
                float chosen = 1.0f;
                for (const float s : kCleanScales) {
                    if (s <= maxScale + 0.01) {
                        chosen = s;
                        break;
                    }
                }
                targetScale = chosen;
                targetW = std::clamp(static_cast<int>(std::lround(logW * chosen)) & ~1, 320, kMaxCpuWidth);
                targetH = std::clamp(static_cast<int>(std::lround(logH * chosen)) & ~1, 240, kMaxCpuHeight);
            } else {
                targetScale = 1.0f;
                targetW = std::clamp(static_cast<int>(std::floor(logW * maxScale)) & ~1, 320, kMaxCpuWidth);
                targetH = std::clamp(static_cast<int>(std::floor(logH * maxScale)) & ~1, 240, kMaxCpuHeight);
            }
        }
    }

    if (targetW == m_sentResizeW && targetH == m_sentResizeH &&
        std::abs(targetScale - m_sentResizeScale) < 0.01f) {
        return;
    }
    m_sentResizeW = targetW;
    m_sentResizeH = targetH;
    m_sentResizeScale = targetScale;

    // ClientMsg::Resize = [1, [width, height, scale]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(1);
    w.startArray(3);
    w.append(static_cast<quint64>(targetW));
    w.append(static_cast<quint64>(targetH));
    w.append(targetScale);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendKey(quint32 evdevKeycode, bool pressed) {
    if (!m_connected.load(std::memory_order_acquire)) return;
    // ClientMsg::Key = [2, [keycode, pressed]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(2);
    w.startArray(2);
    w.append(static_cast<quint64>(evdevKeycode));
    w.append(pressed);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendPointerMotion(double logicalX, double logicalY) {
    if (!m_connected.load(std::memory_order_acquire)) return;
    // ClientMsg::PointerMotion = [3, [x, y]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(3);
    w.startArray(2);
    w.append(logicalX);
    w.append(logicalY);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendPointerButton(quint32 linuxButton, bool pressed) {
    if (!m_connected.load(std::memory_order_acquire)) return;
    // ClientMsg::PointerButton = [4, [button, pressed]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(4);
    w.startArray(2);
    w.append(static_cast<quint64>(linuxButton));
    w.append(pressed);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendPointerAxis(int axis, double value, bool hasDiscrete, qint32 discrete, bool stopFlag) {
    if (!m_connected.load(std::memory_order_acquire)) return;
    // ClientMsg::PointerAxis = [5, [axis, value, discrete_opt, stop]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(5);
    w.startArray(4);
    w.append(axis);
    w.append(value);
    if (hasDiscrete) {
        w.append(static_cast<qint64>(discrete));
    } else {
        w.append(nullptr);
    }
    w.append(stopFlag);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendFrameAck(quint64 frameId) {
    // ClientMsg::FrameAck = [6, [frame_id, decoded_at_ms]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(6);
    w.startArray(2);
    w.append(frameId);
    w.append(static_cast<quint64>(QDateTime::currentMSecsSinceEpoch()));
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendRequestKeyframe() {
    // ClientMsg::RequestKeyframe = [7, []]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(7);
    w.startArray(0);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendPong(quint64 t) {
    // ClientMsg::Pong = [16, [t]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(16);
    w.startArray(1);
    w.append(t);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendBye() {
    // ClientMsg::Bye = [12, []]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(12);
    w.startArray(0);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::onReadyRead() {
    if (!m_proc) return;
    m_readBuf.append(m_proc->readAllStandardOutput());

    bool pendingH264Frame = false;

    while (m_readBuf.size() - m_readPos >= 8) {
        const char* base = m_readBuf.constData() + m_readPos;
        uint32_t bodyLenLe = 0;
        uint32_t payloadLenLe = 0;
        std::memcpy(&bodyLenLe, base, 4);
        std::memcpy(&payloadLenLe, base + 4, 4);
        const uint32_t bodyLen = qFromLittleEndian(bodyLenLe);
        const uint32_t payloadLen = qFromLittleEndian(payloadLenLe);

        if (bodyLen > kMaxBodyLen || payloadLen > kMaxPayloadLen) {
            const quint64 gen = m_gen;
            stop();
            emit failed(gen, QStringLiteral("Invalid video stream frame"));
            return;
        }
        const qsizetype total = 8 + static_cast<qsizetype>(bodyLen) + static_cast<qsizetype>(payloadLen);
        if (m_readBuf.size() - m_readPos < total) {
            break;
        }

        const QByteArray body = QByteArray::fromRawData(base + 8, static_cast<qsizetype>(bodyLen));
        const QByteArray payload = payloadLen > 0
            ? QByteArray::fromRawData(base + 8 + static_cast<qsizetype>(bodyLen), static_cast<qsizetype>(payloadLen))
            : QByteArray();

        handleMessage(body, payload, &pendingH264Frame);
        if (!m_proc) return;
        m_readPos += total;
    }

    if (m_readPos >= m_readBuf.size()) {
        m_readBuf.clear();
        m_readPos = 0;
    } else if (m_readPos >= 65536) {
        m_readBuf.remove(0, m_readPos);
        m_readPos = 0;
    }

    // Latest-frame-wins: convert YUV->BGRA and notify GUI once for the newest decoded frame.
    if (pendingH264Frame) {
        QImage img;
        if (convertCurrentAvFrame(&img)) {
            publishFrame(img);
        }
    }
}

void GliffClient::onFinished(int exitCode, QProcess::ExitStatus) {
    if (m_stopping) return;
    const quint64 gen = m_gen;
    QString errText;
    if (m_proc) {
        errText = QString::fromUtf8(m_proc->readAllStandardError()).trimmed();
        if (errText.size() > 160) {
            errText = errText.left(160);
        }
    }
    stop();
    if (errText.isEmpty()) {
        errText = QStringLiteral("Screen stream exited (status %1)").arg(exitCode);
    }
    emit failed(gen, errText);
}

void GliffClient::handleMessage(const QByteArray& cborBody, const QByteArray& payload, bool* decodedH264) {
    QCborParserError err{};
    const QCborValue root = QCborValue::fromCbor(cborBody, &err);
    if (err.error != QCborError::NoError || !root.isArray()) {
        return;
    }
    const QCborArray outer = root.toArray();
    if (outer.size() < 2) return;

    const int variant = static_cast<int>(outer.at(0).toInteger(-1));
    const QCborArray fields = outer.at(1).toArray();

    switch (variant) {
    case 0: { // HelloAck { version, session, outputs, features }
        m_connected.store(true, std::memory_order_release);
        if (fields.size() >= 2 && fields.at(1).isArray()) {
            const QCborArray sess = fields.at(1).toArray();
            if (sess.size() >= 1) {
                m_headless.store(sess.at(0).toBool(false), std::memory_order_release);
            }
            if (sess.size() >= 2) {
                m_outputName = sess.at(1).toString();
            }
        }
        bool hasClientRepeat = false;
        if (fields.size() >= 4 && fields.at(3).isArray()) {
            const QCborArray feats = fields.at(3).toArray();
            for (const QCborValue& v : feats) {
                if (v.toString() == QLatin1String("client-repeat")) {
                    hasClientRepeat = true;
                    break;
                }
            }
        }
        m_clientRepeat.store(hasClientRepeat, std::memory_order_release);
        // Wait for the first StreamConfig before sending Resize so we know
        // whether the server encodes on GPU (0) or CPU (1).
        break;
    }
    case 1: // StreamConfig
        handleStreamConfig(fields);
        break;
    case 2: // VideoFrame
        handleVideoFrame(fields, payload, decodedH264);
        break;
    case 3: // CursorShape
        handleCursorShape(fields, payload);
        break;
    case 9: { // Error { code, message, version }
        const quint64 gen = m_gen;
        const QString msg = fields.size() >= 2 ? fields.at(1).toString() : QStringLiteral("Screen stream error");
        stop();
        emit failed(gen, msg);
        break;
    }
    case 12: { // Ping { t }
        if (!fields.isEmpty()) {
            sendPong(static_cast<quint64>(fields.at(0).toInteger(0)));
        }
        break;
    }
    default:
        break;
    }
}

void GliffClient::handleStreamConfig(const QCborArray& fields) {
    if (fields.size() < 6) return;
    const int codec = static_cast<int>(fields.at(0).toInteger(1));
    const int prevPipeline = m_serverPipeline;
    const bool firstConfig = !m_sawStreamConfig;
    m_sawStreamConfig = true;
    if (!fields.at(2).isNull() && !fields.at(2).isUndefined()) {
        m_serverPipeline = static_cast<int>(fields.at(2).toInteger(-1));
    }
    const int width = static_cast<int>(fields.at(3).toInteger(0));
    const int height = static_cast<int>(fields.at(4).toInteger(0));
    const uint32_t scaleMilli = static_cast<uint32_t>(std::max<qint64>(100, fields.at(5).toInteger(1000)));
    const QByteArray extradata = fields.size() > 6 ? fields.at(6).toByteArray() : QByteArray();

    m_codec = codec;
    m_streamWidth = width;
    m_streamHeight = height;
    m_scaleMilli = scaleMilli;
    updateLogicalSize();

    // Pace/fps-only StreamConfig updates carry the same codec and dimensions with no
    // keyframe — keep the live H.264 decoder intact so P-frame references aren't wiped!
    if (m_codec == 1) { // H264
        const bool needsReinit = !m_avCtx
            || m_decoderCodec != m_codec
            || m_decoderWidth != m_streamWidth
            || m_decoderHeight != m_streamHeight
            || !extradata.isEmpty();
        if (needsReinit) {
            if (!initH264Decoder(extradata)) {
                const quint64 gen = m_gen;
                stop();
                emit failed(gen, QStringLiteral("Failed to initialize H.264 decoder"));
                return;
            }
            m_decoderCodec = m_codec;
            m_decoderWidth = m_streamWidth;
            m_decoderHeight = m_streamHeight;
        }
    }

    if (firstConfig || prevPipeline != m_serverPipeline) {
        sendResize(m_reqWidth, m_reqHeight, m_reqScale);
    }
}

bool GliffClient::initH264Decoder(const QByteArray& extradata) {
    destroyDecoder();
    const AVCodec* codec = avcodec_find_decoder(AV_CODEC_ID_H264);
    if (!codec) return false;

    m_avCtx = avcodec_alloc_context3(codec);
    if (!m_avCtx) return false;

    // Zero-delay slice threading: never buffers frames across threads while
    // still parallelizing multi-slice OpenH264 frames across up to 4 cores.
    m_avCtx->flags |= AV_CODEC_FLAG_LOW_DELAY;
    m_avCtx->flags2 |= AV_CODEC_FLAG2_FAST;
    m_avCtx->thread_type = FF_THREAD_SLICE;
    m_avCtx->thread_count = std::clamp(QThread::idealThreadCount(), 1, 4);

    if (avcodec_open2(m_avCtx, codec, nullptr) < 0) {
        destroyDecoder();
        return false;
    }

    m_avFrame = av_frame_alloc();
    m_decodedFrame = av_frame_alloc();
    m_avPkt = av_packet_alloc();
    if (!m_avFrame || !m_decodedFrame || !m_avPkt) {
        destroyDecoder();
        return false;
    }
    m_pendingExtradata = extradata;
    return true;
}

void GliffClient::destroyDecoder() {
    if (m_swsCtx) {
        sws_freeContext(m_swsCtx);
        m_swsCtx = nullptr;
    }
    m_swsSrcW = 0;
    m_swsSrcH = 0;
    m_swsSrcFmt = -1;
    m_swsSrcCs = -1;
    m_swsSrcRange = -1;
    m_decoderCodec = -1;
    m_decoderWidth = 0;
    m_decoderHeight = 0;
    if (m_avPkt) {
        av_packet_free(&m_avPkt);
    }
    if (m_avFrame) {
        av_frame_free(&m_avFrame);
    }
    if (m_decodedFrame) {
        av_frame_free(&m_decodedFrame);
    }
    if (m_avCtx) {
        avcodec_free_context(&m_avCtx);
    }
}

bool GliffClient::decodeH264Packet(const QByteArray& bitstream) {
    if (!m_avCtx || !m_avFrame || !m_avPkt || bitstream.isEmpty()) return false;

    QByteArray combined;
    const QByteArray* src = &bitstream;
    if (!m_pendingExtradata.isEmpty()) {
        combined.reserve(m_pendingExtradata.size() + bitstream.size());
        combined.append(m_pendingExtradata);
        combined.append(bitstream);
        m_pendingExtradata.clear();
        src = &combined;
    }

    av_packet_unref(m_avPkt);
    if (av_new_packet(m_avPkt, src->size()) < 0) return false;
    std::memcpy(m_avPkt->data, src->constData(), static_cast<size_t>(src->size()));

    if (avcodec_send_packet(m_avCtx, m_avPkt) < 0) {
        sendRequestKeyframe();
        return false;
    }

    bool decoded = false;
    while (avcodec_receive_frame(m_avCtx, m_avFrame) == 0) {
        av_frame_unref(m_decodedFrame);
        av_frame_move_ref(m_decodedFrame, m_avFrame);
        decoded = true;
    }
    return decoded;
}

bool GliffClient::convertCurrentAvFrame(QImage* outImage) {
    if (!m_decodedFrame || m_decodedFrame->width <= 0 || m_decodedFrame->height <= 0) return false;

    const int w = m_streamWidth > 0 ? std::min(m_streamWidth, m_decodedFrame->width) : m_decodedFrame->width;
    const int h = m_streamHeight > 0 ? std::min(m_streamHeight, m_decodedFrame->height) : m_decodedFrame->height;
    if (w <= 0 || h <= 0) return false;

    // Gliff (both CPU OpenH264 and GPU VA-API) encodes BT.709 limited-range YUV.
    // Explicitly configure sws colorspace details so FFmpeg does not fall back to BT.601.
    const int srcCs = (m_decodedFrame->colorspace == AVCOL_SPC_BT470BG ||
                       m_decodedFrame->colorspace == AVCOL_SPC_SMPTE170M)
        ? SWS_CS_ITU601
        : SWS_CS_ITU709;
    const int srcRange = (m_decodedFrame->color_range == AVCOL_RANGE_JPEG) ? 1 : 0;

    if (!m_swsCtx || m_swsSrcW != m_decodedFrame->width || m_swsSrcH != m_decodedFrame->height ||
        m_swsSrcFmt != m_decodedFrame->format || m_swsSrcCs != srcCs || m_swsSrcRange != srcRange) {
        if (m_swsCtx) sws_freeContext(m_swsCtx);
        // Bilinear chroma upsampling + direct RGBA (Format_RGBX8888) avoids both
        // blocky 4:2:0 color fringes and Qt6 RHI's render-thread BGRA->RGBA swap.
        m_swsCtx = sws_getContext(
            m_decodedFrame->width, m_decodedFrame->height, static_cast<AVPixelFormat>(m_decodedFrame->format),
            m_decodedFrame->width, m_decodedFrame->height, AV_PIX_FMT_RGBA,
            SWS_BILINEAR, nullptr, nullptr, nullptr);
        if (m_swsCtx) {
            sws_setColorspaceDetails(
                m_swsCtx,
                sws_getCoefficients(srcCs), srcRange,
                sws_getCoefficients(SWS_CS_ITU709), 1,
                0, 1 << 16, 1 << 16);
        }
        m_swsSrcW = m_decodedFrame->width;
        m_swsSrcH = m_decodedFrame->height;
        m_swsSrcFmt = m_decodedFrame->format;
        m_swsSrcCs = srcCs;
        m_swsSrcRange = srcRange;
    }
    if (!m_swsCtx) return false;

    // Reuse a 3-slot ring buffer when detached so we don't malloc 8-16 MB every frame.
    m_frameRingIdx = (m_frameRingIdx + 1) % 3;
    QImage& slot = m_frameRing[m_frameRingIdx];
    if (slot.width() != m_decodedFrame->width || slot.height() != m_decodedFrame->height ||
        slot.format() != QImage::Format_RGBX8888 || !slot.isDetached()) {
        slot = QImage(m_decodedFrame->width, m_decodedFrame->height, QImage::Format_RGBX8888);
    }

    uint8_t* dstData[4] = { slot.bits(), nullptr, nullptr, nullptr };
    int dstLinesize[4] = { static_cast<int>(slot.bytesPerLine()), 0, 0, 0 };
    sws_scale(m_swsCtx, m_decodedFrame->data, m_decodedFrame->linesize, 0, m_decodedFrame->height, dstData, dstLinesize);

    *outImage = (w == slot.width() && h == slot.height()) ? slot : slot.copy(0, 0, w, h);
    return true;
}

void GliffClient::publishFrame(const QImage& img) {
    if (img.isNull()) return;
    const bool sizeChanged = (img.width() != m_reportedWidth || img.height() != m_reportedHeight);
    if (!m_gotFirstFrame || sizeChanged) {
        m_gotFirstFrame = true;
        m_connectTimer.stop();
        m_reportedWidth = img.width();
        m_reportedHeight = img.height();
        const QString info = QStringLiteral("%1×%2").arg(img.width()).arg(img.height());
        emit connected(m_gen, info);
    }
    {
        QMutexLocker lock(&m_latestFrameMu);
        m_latestFrame = img;
    }
    if (!m_frameNotified.exchange(true, std::memory_order_acq_rel)) {
        emit frameAvailable(m_gen);
    }
}

void GliffClient::handleVideoFrame(const QCborArray& fields, const QByteArray& payload, bool* decodedH264) {
    if (fields.size() < 5) return;
    const quint64 frameId = static_cast<quint64>(fields.at(0).toInteger(0));
    const uint32_t dataLen = static_cast<uint32_t>(fields.at(4).toInteger(0));
    if (static_cast<qsizetype>(dataLen) > payload.size()) return;

    const QByteArray mainData = QByteArray::fromRawData(payload.constData(), static_cast<qsizetype>(dataLen));

    if (m_codec == 0 && m_streamWidth > 0 && m_streamHeight > 0) {
        // RawBgra (force opaque top byte for QImage::Format_RGB32)
        if (mainData.size() >= m_streamWidth * m_streamHeight * 4) {
            QImage img(m_streamWidth, m_streamHeight, QImage::Format_RGB32);
            const auto* src = reinterpret_cast<const uchar*>(mainData.constData());
            for (int y = 0; y < m_streamHeight; ++y) {
                const uchar* srcRow = src + static_cast<qsizetype>(y) * m_streamWidth * 4;
                uchar* dstRow = img.scanLine(y);
                for (int x = 0; x < m_streamWidth; ++x) {
                    uint32_t px = 0;
                    std::memcpy(&px, srcRow + x * 4, sizeof(px));
                    px |= 0xFF000000u;
                    std::memcpy(dstRow + x * 4, &px, sizeof(px));
                }
            }
            sendFrameAck(frameId);
            publishFrame(img);
            return;
        }
    } else if (m_codec == 1) {
        if (decodeH264Packet(mainData)) {
            *decodedH264 = true;
        }
    }

    sendFrameAck(frameId);
}

void GliffClient::handleCursorShape(const QCborArray& fields, const QByteArray& payload) {
    if (fields.size() < 6) return;
    const int w = static_cast<int>(fields.at(1).toInteger(0));
    const int h = static_cast<int>(fields.at(2).toInteger(0));
    const int hotX = static_cast<int>(fields.at(3).toInteger(0));
    const int hotY = static_cast<int>(fields.at(4).toInteger(0));
    const uint32_t argbLen = static_cast<uint32_t>(fields.at(5).toInteger(0));

    const qsizetype needed = static_cast<qsizetype>(w) * static_cast<qsizetype>(h) * 4;
    const bool validBounds = w > 0 && h > 0 && w <= 1024 && h <= 1024
        && hotX >= 0 && hotX < w && hotY >= 0 && hotY < h
        && static_cast<qsizetype>(argbLen) <= payload.size()
        && static_cast<qsizetype>(argbLen) >= needed;

    const auto* raw = reinterpret_cast<const uchar*>(payload.constData());
    if (!validBounds || !hasVisibleCursorShape(raw, needed)) {
        emit cursorChanged(m_gen, QImage(), QPoint());
        return;
    }

    QImage shape(raw, w, h, w * 4, QImage::Format_ARGB32_Premultiplied);
    emit cursorChanged(m_gen, shape.copy(), QPoint(hotX, hotY));
}

} // namespace omamox
