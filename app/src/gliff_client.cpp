#include "gliff_client.h"

#include <QCborArray>
#include <QCborStreamWriter>
#include <QCborValue>
#include <QDateTime>
#include <QtEndian>

extern "C" {
#include <libavcodec/avcodec.h>
#include <libavutil/imgutils.h>
#include <libswscale/swscale.h>
}

#include <algorithm>
#include <cstring>

namespace omamox {

namespace {

constexpr uint32_t kMaxBodyLen = 1u << 20;
constexpr uint32_t kMaxPayloadLen = 128u << 20;
constexpr uint16_t kProtocolVersion = 1;

} // namespace

GliffClient::GliffClient(QObject* parent) : QObject(parent) {
    m_connectTimer.setSingleShot(true);
    m_connectTimer.setInterval(6000);
    connect(&m_connectTimer, &QTimer::timeout, this, [this]() {
        if (!m_gotFirstFrame && m_proc) {
            const QString err = m_connected
                ? QStringLiteral("Gliff timed out waiting for first frame")
                : QStringLiteral("Gliff server unavailable");
            stop();
            emit failed(err);
        }
    });
}

GliffClient::~GliffClient() {
    stop();
    destroyDecoder();
}

void GliffClient::start(const QString& program, const QStringList& args, int width, int height, float scale) {
    stop();
    destroyDecoder();

    m_reqWidth = std::max(320, width & ~1);
    m_reqHeight = std::max(240, height & ~1);
    m_reqScale = std::max(1.0f, scale);
    m_readBuf.clear();
    m_connected = false;
    m_stopping = false;
    m_gotFirstFrame = false;
    m_reportedWidth = 0;
    m_reportedHeight = 0;
    m_cursors.clear();
    m_cursorVisible = false;
    m_outputName.clear();
    m_pendingExtradata.clear();

    m_proc = new QProcess(this);
    m_proc->setProcessChannelMode(QProcess::SeparateChannels);
    connect(m_proc, &QProcess::readyReadStandardOutput, this, &GliffClient::onReadyRead);
    connect(m_proc, &QProcess::finished, this, &GliffClient::onFinished);
    connect(m_proc, &QProcess::errorOccurred, this, [this](QProcess::ProcessError) {
        if (m_stopping) return;
        const QString msg = m_proc ? m_proc->errorString() : QStringLiteral("Process error");
        stop();
        emit failed(msg);
    });

    m_proc->start(program, args);
    if (!m_proc->waitForStarted(2000)) {
        const QString msg = m_proc->errorString();
        stop();
        emit failed(QStringLiteral("Failed to launch SSH for Gliff: %1").arg(msg));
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
        if (!m_proc->waitForFinished(250)) {
            m_proc->terminate();
            if (!m_proc->waitForFinished(250)) {
                m_proc->kill();
                m_proc->waitForFinished(150);
            }
        }
    }
    m_proc->disconnect(this);
    m_proc->deleteLater();
    m_proc = nullptr;
    m_connected = false;
    m_readBuf.clear();
}

double GliffClient::logicalWidth() const {
    if (m_streamWidth <= 0) return static_cast<double>(m_reqWidth);
    const double s = std::max(0.1, m_scaleMilli / 1000.0);
    return m_streamWidth / s;
}

double GliffClient::logicalHeight() const {
    if (m_streamHeight <= 0) return static_cast<double>(m_reqHeight);
    const double s = std::max(0.1, m_scaleMilli / 1000.0);
    return m_streamHeight / s;
}

void GliffClient::sendFrame(const QByteArray& cborBody, const QByteArray& payload) {
    if (!m_proc || m_proc->state() != QProcess::Running) return;
    uint32_t hdr[2];
    hdr[0] = qToLittleEndian(static_cast<uint32_t>(cborBody.size()));
    hdr[1] = qToLittleEndian(static_cast<uint32_t>(payload.size()));
    m_proc->write(reinterpret_cast<const char*>(hdr), sizeof(hdr));
    m_proc->write(cborBody);
    if (!payload.isEmpty()) {
        m_proc->write(payload);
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
    w.append(4096);
    w.append(4096);
    w.startArray(1);
    w.append(2); // ChromaMode::Single420
    w.endArray();
    w.startArray(0); // features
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
    if (!m_connected) return;

    // ClientMsg::Resize = [1, [width, height, scale]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(1);
    w.startArray(3);
    w.append(static_cast<quint64>(m_reqWidth));
    w.append(static_cast<quint64>(m_reqHeight));
    w.append(m_reqScale);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendKey(uint32_t evdevKeycode, bool pressed) {
    if (!m_connected) return;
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
    if (!m_connected) return;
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

void GliffClient::sendPointerButton(uint32_t linuxButton, bool pressed) {
    if (!m_connected) return;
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

void GliffClient::sendPointerAxis(int axis, double value, bool hasDiscrete, int32_t discrete, bool stop) {
    if (!m_connected) return;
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
    w.append(stop);
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendFrameAck(uint64_t frameId) {
    // ClientMsg::FrameAck = [6, [frame_id, decoded_at_ms]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(6);
    w.startArray(2);
    w.append(static_cast<quint64>(frameId));
    w.append(static_cast<quint64>(QDateTime::currentMSecsSinceEpoch()));
    w.endArray();
    w.endArray();
    sendFrame(buf);
}

void GliffClient::sendPong(uint64_t t) {
    // ClientMsg::Pong = [16, [t]]
    QByteArray buf;
    QCborStreamWriter w(&buf);
    w.startArray(2);
    w.append(16);
    w.startArray(1);
    w.append(static_cast<quint64>(t));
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

    while (m_readBuf.size() >= 8) {
        uint32_t bodyLenLe = 0;
        uint32_t payloadLenLe = 0;
        std::memcpy(&bodyLenLe, m_readBuf.constData(), 4);
        std::memcpy(&payloadLenLe, m_readBuf.constData() + 4, 4);
        const uint32_t bodyLen = qFromLittleEndian(bodyLenLe);
        const uint32_t payloadLen = qFromLittleEndian(payloadLenLe);

        if (bodyLen > kMaxBodyLen || payloadLen > kMaxPayloadLen) {
            stop();
            emit failed(QStringLiteral("Invalid Gliff wire frame"));
            return;
        }
        const qsizetype total = 8 + static_cast<qsizetype>(bodyLen) + static_cast<qsizetype>(payloadLen);
        if (m_readBuf.size() < total) {
            return;
        }

        const QByteArray body = m_readBuf.mid(8, static_cast<qsizetype>(bodyLen));
        const QByteArray payload = payloadLen > 0
            ? m_readBuf.mid(8 + static_cast<qsizetype>(bodyLen), static_cast<qsizetype>(payloadLen))
            : QByteArray();
        m_readBuf.remove(0, total);

        handleMessage(body, payload);
        if (!m_proc) return;
    }
}

void GliffClient::onFinished(int exitCode, QProcess::ExitStatus) {
    if (m_stopping) return;
    QString errText;
    if (m_proc) {
        errText = QString::fromUtf8(m_proc->readAllStandardError()).trimmed();
        if (errText.size() > 160) {
            errText = errText.left(160);
        }
    }
    stop();
    if (errText.isEmpty()) {
        errText = QStringLiteral("Gliff exited (status %1)").arg(exitCode);
    }
    emit failed(errText);
}

void GliffClient::handleMessage(const QByteArray& cborBody, const QByteArray& payload) {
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
        m_connected = true;
        if (fields.size() >= 2 && fields.at(1).isArray()) {
            const QCborArray sess = fields.at(1).toArray();
            if (sess.size() >= 2) {
                m_outputName = sess.at(1).toString();
            }
        }
        sendResize(m_reqWidth, m_reqHeight, m_reqScale);
        break;
    }
    case 1: // StreamConfig
        handleStreamConfig(fields);
        break;
    case 2: // VideoFrame
        handleVideoFrame(fields, payload);
        break;
    case 3: // CursorShape
        handleCursorShape(fields, payload);
        break;
    case 4: // CursorPos
        handleCursorPos(fields);
        break;
    case 9: { // Error { code, message, version }
        const QString msg = fields.size() >= 2 ? fields.at(1).toString() : QStringLiteral("Gliff server error");
        stop();
        emit failed(msg);
        break;
    }
    case 12: { // Ping { t }
        if (!fields.isEmpty()) {
            sendPong(static_cast<uint64_t>(fields.at(0).toInteger(0)));
        }
        break;
    }
    default:
        break;
    }
}

void GliffClient::handleStreamConfig(const QCborArray& fields) {
    if (fields.size() < 6) return;
    m_codec = static_cast<int>(fields.at(0).toInteger(1));
    m_streamWidth = static_cast<int>(fields.at(3).toInteger(0));
    m_streamHeight = static_cast<int>(fields.at(4).toInteger(0));
    m_scaleMilli = static_cast<uint32_t>(std::max<qint64>(100, fields.at(5).toInteger(1000)));
    const QByteArray extradata = fields.size() > 6 ? fields.at(6).toByteArray() : QByteArray();

    if (m_codec == 1) { // H264
        if (!initH264Decoder(extradata)) {
            stop();
            emit failed(QStringLiteral("Failed to initialize H.264 decoder"));
            return;
        }
    }
}

bool GliffClient::initH264Decoder(const QByteArray& extradata) {
    destroyDecoder();
    const AVCodec* codec = avcodec_find_decoder(AV_CODEC_ID_H264);
    if (!codec) return false;

    m_avCtx = avcodec_alloc_context3(codec);
    if (!m_avCtx) return false;

    m_avCtx->flags |= AV_CODEC_FLAG_LOW_DELAY;
    m_avCtx->thread_count = 2;

    if (avcodec_open2(m_avCtx, codec, nullptr) < 0) {
        destroyDecoder();
        return false;
    }

    m_avFrame = av_frame_alloc();
    m_avPkt = av_packet_alloc();
    if (!m_avFrame || !m_avPkt) {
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
    if (m_avPkt) {
        av_packet_free(&m_avPkt);
    }
    if (m_avFrame) {
        av_frame_free(&m_avFrame);
    }
    if (m_avCtx) {
        avcodec_free_context(&m_avCtx);
    }
}

bool GliffClient::decodeH264Frame(const QByteArray& bitstream, QImage* outImage) {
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
        return false;
    }

    bool decoded = false;
    while (avcodec_receive_frame(m_avCtx, m_avFrame) == 0) {
        const int w = m_streamWidth > 0 ? std::min(m_streamWidth, m_avFrame->width) : m_avFrame->width;
        const int h = m_streamHeight > 0 ? std::min(m_streamHeight, m_avFrame->height) : m_avFrame->height;
        if (w <= 0 || h <= 0) continue;

        if (!m_swsCtx || m_swsSrcW != m_avFrame->width || m_swsSrcH != m_avFrame->height || m_swsSrcFmt != m_avFrame->format) {
            if (m_swsCtx) sws_freeContext(m_swsCtx);
            m_swsCtx = sws_getContext(
                m_avFrame->width, m_avFrame->height, static_cast<AVPixelFormat>(m_avFrame->format),
                m_avFrame->width, m_avFrame->height, AV_PIX_FMT_BGRA,
                SWS_BILINEAR, nullptr, nullptr, nullptr);
            m_swsSrcW = m_avFrame->width;
            m_swsSrcH = m_avFrame->height;
            m_swsSrcFmt = m_avFrame->format;
        }
        if (!m_swsCtx) continue;

        QImage fullImg(m_avFrame->width, m_avFrame->height, QImage::Format_RGB32);
        uint8_t* dstData[4] = { fullImg.bits(), nullptr, nullptr, nullptr };
        int dstLinesize[4] = { static_cast<int>(fullImg.bytesPerLine()), 0, 0, 0 };
        sws_scale(m_swsCtx, m_avFrame->data, m_avFrame->linesize, 0, m_avFrame->height, dstData, dstLinesize);

        *outImage = (w == fullImg.width() && h == fullImg.height())
            ? fullImg
            : fullImg.copy(0, 0, w, h);
        decoded = true;
    }
    return decoded;
}

void GliffClient::handleVideoFrame(const QCborArray& fields, const QByteArray& payload) {
    if (fields.size() < 5) return;
    const uint64_t frameId = static_cast<uint64_t>(fields.at(0).toInteger(0));
    const uint32_t dataLen = static_cast<uint32_t>(fields.at(4).toInteger(0));
    if (static_cast<qsizetype>(dataLen) > payload.size()) return;

    const QByteArray mainData = payload.left(static_cast<qsizetype>(dataLen));
    QImage img;

    if (m_codec == 0 && m_streamWidth > 0 && m_streamHeight > 0) {
        // RawBgra (force opaque top byte for QImage::Format_RGB32)
        if (mainData.size() >= m_streamWidth * m_streamHeight * 4) {
            img = QImage(m_streamWidth, m_streamHeight, QImage::Format_RGB32);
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
        }
    } else if (m_codec == 1) {
        decodeH264Frame(mainData, &img);
    }

    sendFrameAck(frameId);

    if (!img.isNull()) {
        const bool sizeChanged = (img.width() != m_reportedWidth || img.height() != m_reportedHeight);
        if (!m_gotFirstFrame || sizeChanged) {
            m_gotFirstFrame = true;
            m_connectTimer.stop();
            m_reportedWidth = img.width();
            m_reportedHeight = img.height();
            const QString info = m_outputName.isEmpty()
                ? QStringLiteral("Gliff · %1×%2").arg(img.width()).arg(img.height())
                : QStringLiteral("Gliff (%1) · %2×%3").arg(m_outputName).arg(img.width()).arg(img.height());
            emit connected(info);
        }
        emit frameReady(img);
    }
}

void GliffClient::handleCursorShape(const QCborArray& fields, const QByteArray& payload) {
    if (fields.size() < 6) return;
    const uint32_t id = static_cast<uint32_t>(fields.at(0).toInteger(0));
    const int w = static_cast<int>(fields.at(1).toInteger(0));
    const int h = static_cast<int>(fields.at(2).toInteger(0));
    const int hotX = static_cast<int>(fields.at(3).toInteger(0));
    const int hotY = static_cast<int>(fields.at(4).toInteger(0));
    const uint32_t argbLen = static_cast<uint32_t>(fields.at(5).toInteger(0));

    if (w <= 0 || h <= 0 || w > 256 || h > 256 || static_cast<qsizetype>(argbLen) > payload.size() || argbLen < static_cast<uint32_t>(w * h * 4)) {
        return;
    }
    QImage shape(reinterpret_cast<const uchar*>(payload.constData()), w, h, w * 4, QImage::Format_ARGB32_Premultiplied);
    m_cursors.insert(id, CursorInfo{shape.copy(), QPoint(hotX, hotY)});
    if (id == m_cursorShapeId && m_cursorVisible) {
        const auto& c = m_cursors[id];
        emit cursorChanged(c.image, c.hotspot, m_cursorX, m_cursorY, true);
    }
}

void GliffClient::handleCursorPos(const QCborArray& fields) {
    if (fields.size() < 4) return;
    m_cursorX = fields.at(0).toDouble(0.0);
    m_cursorY = fields.at(1).toDouble(0.0);
    m_cursorShapeId = static_cast<uint32_t>(fields.at(2).toInteger(0));
    m_cursorVisible = fields.at(3).toBool(false);
    const auto it = m_cursors.constFind(m_cursorShapeId);
    if (it != m_cursors.constEnd()) {
        emit cursorChanged(it->image, it->hotspot, m_cursorX, m_cursorY, m_cursorVisible);
    } else {
        emit cursorChanged(QImage(), QPoint(), m_cursorX, m_cursorY, false);
    }
}

} // namespace omamox
