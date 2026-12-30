#include "vnc_client.h"

#include <QRandomGenerator>
#include <QUrl>
#include <QtEndian>

#include <algorithm>
#include <cstring>

namespace omamox {

namespace {

constexpr uint32_t kShiftLeft = 0xffe1;
// QEMU passes on one key event every 10 ms and drops what doesn't fit its queue, about 340 events
constexpr int kKeyEventMs = 11;

uint16_t readBe16(const uchar* p) {
    return static_cast<uint16_t>((uint16_t(p[0]) << 8) | uint16_t(p[1]));
}

uint32_t readBe32(const uchar* p) {
    return (uint32_t(p[0]) << 24) | (uint32_t(p[1]) << 16) | (uint32_t(p[2]) << 8) | uint32_t(p[3]);
}

void writeBe16(uchar* p, uint16_t v) {
    p[0] = static_cast<uchar>((v >> 8) & 0xff);
    p[1] = static_cast<uchar>(v & 0xff);
}

void writeBe32(uchar* p, uint32_t v) {
    p[0] = static_cast<uchar>((v >> 24) & 0xff);
    p[1] = static_cast<uchar>((v >> 16) & 0xff);
    p[2] = static_cast<uchar>((v >> 8) & 0xff);
    p[3] = static_cast<uchar>(v & 0xff);
}

} // namespace

VncClient::VncClient(QObject* parent) : QObject(parent) {
    m_connectTimer.setSingleShot(true);
    m_connectTimer.setInterval(6000);
    connect(&m_connectTimer, &QTimer::timeout, this, [this]() {
        if (m_state != State::Running && m_state != State::Idle) {
            failAndStop(QStringLiteral("QEMU VNC connection timed out"));
        }
    });
    m_keyTimer.setSingleShot(true);
    m_keyTimer.setTimerType(Qt::PreciseTimer);
    connect(&m_keyTimer, &QTimer::timeout, this, &VncClient::sendNextKey);
}

VncClient::~VncClient() {
    stop();
}

void VncClient::startLocal(const QString& unixSocketPath) {
    stop();
    if (unixSocketPath.isEmpty()) {
        emit failed(QStringLiteral("QEMU VNC socket unavailable"));
        return;
    }

    m_useWs = false;
    m_state = State::RfbVersion;
    m_local = new QLocalSocket(this);
    connect(m_local, &QLocalSocket::connected, this, &VncClient::onTransportConnected);
    connect(m_local, &QLocalSocket::readyRead, this, &VncClient::onTransportReadyRead);
    connect(m_local, &QLocalSocket::disconnected, this, [this]() {
        if (m_state != State::Idle) failAndStop(QStringLiteral("QEMU VNC disconnected"));
    });
    connect(m_local, &QLocalSocket::errorOccurred, this, [this](QLocalSocket::LocalSocketError) {
        if (m_state != State::Idle) {
            failAndStop(m_local ? m_local->errorString() : QStringLiteral("VNC socket error"));
        }
    });

    m_connectTimer.start();
    m_local->connectToServer(unixSocketPath);
}

void VncClient::startWebSocket(const QString& wsUrl, const QString& bearerToken) {
    stop();
    const QUrl url(wsUrl);
    if (!url.isValid() || url.host().isEmpty()) {
        emit failed(QStringLiteral("Invalid remote VNC URL"));
        return;
    }

    const bool tls = url.scheme().compare(QStringLiteral("wss"), Qt::CaseInsensitive) == 0 ||
                     url.scheme().compare(QStringLiteral("https"), Qt::CaseInsensitive) == 0;
    const quint16 port = static_cast<quint16>(url.port(tls ? 443 : 80));

    m_useWs = true;
    m_wsToken = bearerToken;
    m_wsPath = url.path(QUrl::FullyEncoded);
    if (m_wsPath.isEmpty()) m_wsPath = QStringLiteral("/");
    if (url.hasQuery()) m_wsPath += QLatin1Char('?') + url.query(QUrl::FullyEncoded);
    m_wsHostHeader = (port == (tls ? 443 : 80)) ? url.host() : QStringLiteral("%1:%2").arg(url.host()).arg(port);
    m_state = State::WsHandshake;

    if (tls) {
        auto* ssl = new QSslSocket(this);
        m_tcp = ssl;
        connect(ssl, &QSslSocket::encrypted, this, &VncClient::onTransportConnected);
        connect(ssl, &QAbstractSocket::readyRead, this, &VncClient::onTransportReadyRead);
        connect(ssl, &QAbstractSocket::disconnected, this, [this]() {
            if (m_state != State::Idle) failAndStop(QStringLiteral("Remote VNC disconnected"));
        });
        connect(ssl, &QAbstractSocket::errorOccurred, this, [this](QAbstractSocket::SocketError) {
            if (m_state != State::Idle) {
                failAndStop(m_tcp ? m_tcp->errorString() : QStringLiteral("Remote VNC error"));
            }
        });
        m_connectTimer.start();
        ssl->connectToHostEncrypted(url.host(), port);
    } else {
        m_tcp = new QTcpSocket(this);
        connect(m_tcp, &QAbstractSocket::connected, this, &VncClient::onTransportConnected);
        connect(m_tcp, &QAbstractSocket::readyRead, this, &VncClient::onTransportReadyRead);
        connect(m_tcp, &QAbstractSocket::disconnected, this, [this]() {
            if (m_state != State::Idle) failAndStop(QStringLiteral("Remote VNC disconnected"));
        });
        connect(m_tcp, &QAbstractSocket::errorOccurred, this, [this](QAbstractSocket::SocketError) {
            if (m_state != State::Idle) {
                failAndStop(m_tcp ? m_tcp->errorString() : QStringLiteral("Remote VNC error"));
            }
        });
        m_connectTimer.start();
        m_tcp->connectToHost(url.host(), port);
    }
}

void VncClient::stop() {
    m_connectTimer.stop();
    m_keyTimer.stop();
    m_pendingKeys.clear();
    m_state = State::Idle;
    m_wsBuf.clear();
    m_rfbBuf.clear();
    m_inFbUpdate = false;
    m_rectsRemaining = 0;
    m_firstFrameSent = false;

    if (m_local) {
        m_local->disconnect(this);
        m_local->abort();
        m_local->deleteLater();
        m_local = nullptr;
    }
    if (m_tcp) {
        m_tcp->disconnect(this);
        m_tcp->abort();
        m_tcp->deleteLater();
        m_tcp = nullptr;
    }
}

void VncClient::failAndStop(const QString& reason) {
    stop();
    emit failed(reason);
}

void VncClient::onTransportConnected() {
    if (m_useWs && m_tcp) {
        QByteArray nonce(16, Qt::Uninitialized);
        for (int i = 0; i < 16; ++i) {
            nonce[i] = static_cast<char>(QRandomGenerator::global()->bounded(256));
        }
        QByteArray req;
        req += "GET " + m_wsPath.toUtf8() + " HTTP/1.1\r\n";
        req += "Host: " + m_wsHostHeader.toUtf8() + "\r\n";
        req += "Upgrade: websocket\r\n";
        req += "Connection: Upgrade\r\n";
        req += "Sec-WebSocket-Version: 13\r\n";
        req += "Sec-WebSocket-Key: " + nonce.toBase64() + "\r\n";
        if (!m_wsToken.isEmpty()) {
            req += "Authorization: Bearer " + m_wsToken.toUtf8() + "\r\n";
        }
        req += "\r\n";
        m_tcp->write(req);
    }
}

void VncClient::onTransportReadyRead() {
    if (!m_useWs) {
        if (!m_local) return;
        feedRfbBytes(m_local->readAll());
        return;
    }
    if (!m_tcp) return;
    m_wsBuf.append(m_tcp->readAll());

    if (m_state == State::WsHandshake) {
        const qsizetype hdrEnd = m_wsBuf.indexOf("\r\n\r\n");
        if (hdrEnd < 0) return;
        const QByteArray hdr = m_wsBuf.left(hdrEnd);
        m_wsBuf.remove(0, hdrEnd + 4);
        if (!hdr.startsWith("HTTP/1.1 101")) {
            failAndStop(QStringLiteral("Remote VNC WebSocket rejected"));
            return;
        }
        m_state = State::RfbVersion;
    }

    processWebSocketFrames();
}

void VncClient::processWebSocketFrames() {
    while (m_wsBuf.size() >= 2) {
        const auto* b = reinterpret_cast<const uchar*>(m_wsBuf.constData());
        const uint8_t opcode = b[0] & 0x0f;
        const bool masked = (b[1] & 0x80) != 0;
        uint64_t len = b[1] & 0x7f;
        qsizetype pos = 2;

        if (len == 126) {
            if (m_wsBuf.size() < 4) return;
            len = readBe16(b + 2);
            pos = 4;
        } else if (len == 127) {
            if (m_wsBuf.size() < 10) return;
            len = (uint64_t(readBe32(b + 2)) << 32) | uint64_t(readBe32(b + 6));
            pos = 10;
        }
        if (masked) pos += 4;
        if (static_cast<uint64_t>(m_wsBuf.size() - pos) < len) return;

        QByteArray payload = m_wsBuf.mid(pos, static_cast<qsizetype>(len));
        if (masked) {
            const uchar* mask = b + (pos - 4);
            for (qsizetype i = 0; i < payload.size(); ++i) {
                payload[i] = static_cast<char>(static_cast<uchar>(payload[i]) ^ mask[i & 3]);
            }
        }
        m_wsBuf.remove(0, pos + static_cast<qsizetype>(len));

        if (opcode == 0x8) { // Close
            failAndStop(QStringLiteral("Remote VNC closed"));
            return;
        } else if (opcode == 0x9) { // Ping -> Pong
            if (m_tcp) {
                QByteArray pong;
                pong.append(static_cast<char>(0x8a));
                pong.append(static_cast<char>(0x80 | std::min<qsizetype>(125, payload.size())));
                const uint32_t m = QRandomGenerator::global()->generate();
                uchar mk[4] = { uchar(m >> 24), uchar(m >> 16), uchar(m >> 8), uchar(m) };
                pong.append(reinterpret_cast<const char*>(mk), 4);
                for (qsizetype i = 0; i < std::min<qsizetype>(125, payload.size()); ++i) {
                    pong.append(static_cast<char>(static_cast<uchar>(payload[i]) ^ mk[i & 3]));
                }
                m_tcp->write(pong);
            }
        } else if (opcode == 0x2 || opcode == 0x0) {
            feedRfbBytes(payload);
            if (m_state == State::Idle) return;
        }
    }
}

void VncClient::writeRfb(const QByteArray& raw) {
    if (!m_useWs) {
        if (m_local && m_local->state() == QLocalSocket::ConnectedState) {
            m_local->write(raw);
        }
        return;
    }
    if (!m_tcp || m_tcp->state() != QAbstractSocket::ConnectedState) return;

    QByteArray frame;
    frame.reserve(raw.size() + 14);
    frame.append(static_cast<char>(0x82)); // FIN + binary
    const uint64_t len = static_cast<uint64_t>(raw.size());
    if (len < 126) {
        frame.append(static_cast<char>(0x80 | len));
    } else if (len <= 0xffff) {
        frame.append(static_cast<char>(0x80 | 126));
        uchar ext[2];
        writeBe16(ext, static_cast<uint16_t>(len));
        frame.append(reinterpret_cast<const char*>(ext), 2);
    } else {
        frame.append(static_cast<char>(0x80 | 127));
        uchar ext[8];
        writeBe32(ext, static_cast<uint32_t>(len >> 32));
        writeBe32(ext + 4, static_cast<uint32_t>(len & 0xffffffffu));
        frame.append(reinterpret_cast<const char*>(ext), 8);
    }
    const uint32_t m = QRandomGenerator::global()->generate();
    uchar mk[4] = { uchar(m >> 24), uchar(m >> 16), uchar(m >> 8), uchar(m) };
    frame.append(reinterpret_cast<const char*>(mk), 4);
    for (qsizetype i = 0; i < raw.size(); ++i) {
        frame.append(static_cast<char>(static_cast<uchar>(raw[i]) ^ mk[i & 3]));
    }
    m_tcp->write(frame);
}

void VncClient::feedRfbBytes(const QByteArray& bytes) {
    m_rfbBuf.append(bytes);
    processRfb();
}

void VncClient::processRfb() {
    while (m_state != State::Idle) {
        if (m_state == State::RfbVersion) {
            if (m_rfbBuf.size() < 12) return;
            const QByteArray srvVer = m_rfbBuf.left(12);
            m_rfbBuf.remove(0, 12);
            if (!srvVer.startsWith("RFB ")) {
                failAndStop(QStringLiteral("Invalid VNC handshake"));
                return;
            }
            writeRfb(QByteArrayLiteral("RFB 003.008\n"));
            m_state = State::RfbSecurity;
        } else if (m_state == State::RfbSecurity) {
            if (m_rfbBuf.isEmpty()) return;
            const uint8_t count = static_cast<uint8_t>(m_rfbBuf[0]);
            if (count == 0) {
                failAndStop(QStringLiteral("VNC server rejected connection"));
                return;
            }
            if (m_rfbBuf.size() < 1 + count) return;
            bool hasNone = false;
            for (int i = 0; i < count; ++i) {
                if (static_cast<uint8_t>(m_rfbBuf[1 + i]) == 1) hasNone = true;
            }
            m_rfbBuf.remove(0, 1 + count);
            if (!hasNone) {
                failAndStop(QStringLiteral("VNC server requires unsupported auth"));
                return;
            }
            writeRfb(QByteArray(1, '\x01')); // Security None
            m_state = State::RfbSecurityResult;
        } else if (m_state == State::RfbSecurityResult) {
            if (m_rfbBuf.size() < 4) return;
            const uint32_t res = readBe32(reinterpret_cast<const uchar*>(m_rfbBuf.constData()));
            m_rfbBuf.remove(0, 4);
            if (res != 0) {
                failAndStop(QStringLiteral("VNC security handshake failed"));
                return;
            }
            writeRfb(QByteArray(1, '\x01')); // ClientInit shared=1
            m_state = State::RfbServerInit;
        } else if (m_state == State::RfbServerInit) {
            if (m_rfbBuf.size() < 24) return;
            const auto* p = reinterpret_cast<const uchar*>(m_rfbBuf.constData());
            const uint16_t w = readBe16(p);
            const uint16_t h = readBe16(p + 2);
            const uint32_t nameLen = readBe32(p + 20);
            if (nameLen > 4096) {
                failAndStop(QStringLiteral("Invalid VNC ServerInit"));
                return;
            }
            if (m_rfbBuf.size() < static_cast<qsizetype>(24 + nameLen)) return;
            m_rfbBuf.remove(0, static_cast<qsizetype>(24 + nameLen));

            if (w == 0 || h == 0 || w > 8192 || h > 8192) {
                failAndStop(QStringLiteral("Invalid VNC framebuffer size"));
                return;
            }
            m_fb = QImage(w, h, QImage::Format_RGB32);
            m_fb.fill(Qt::black);
            m_state = State::Running;
            m_connectTimer.stop();
            sendSetPixelFormatAndEncodings();
            sendFramebufferUpdateRequest(false);
            emit connected(QStringLiteral("QEMU VNC · %1×%2").arg(w).arg(h));
        } else if (m_state == State::Running) {
            if (m_inFbUpdate) {
                while (m_rectsRemaining > 0) {
                    if (m_rfbBuf.size() < 12) return;
                    const auto* rh = reinterpret_cast<const uchar*>(m_rfbBuf.constData());
                    const uint16_t rx = readBe16(rh);
                    const uint16_t ry = readBe16(rh + 2);
                    const uint16_t rw = readBe16(rh + 4);
                    const uint16_t rhgt = readBe16(rh + 6);
                    const int32_t enc = static_cast<int32_t>(readBe32(rh + 8));

                    if (enc == -223) { // DesktopSize pseudo-encoding
                        m_rfbBuf.remove(0, 12);
                        if (rw > 0 && rhgt > 0 && rw <= 8192 && rhgt <= 8192) {
                            m_fb = QImage(rw, rhgt, QImage::Format_RGB32);
                            m_fb.fill(Qt::black);
                            emit connected(QStringLiteral("QEMU VNC · %1×%2").arg(rw).arg(rhgt));
                        }
                        --m_rectsRemaining;
                    } else if (enc == 0) { // Raw
                        const qsizetype bytes = static_cast<qsizetype>(rw) * static_cast<qsizetype>(rhgt) * 4;
                        if (m_rfbBuf.size() < 12 + bytes) return;
                        const uchar* src = reinterpret_cast<const uchar*>(m_rfbBuf.constData()) + 12;
                        for (int y = 0; y < rhgt; ++y) {
                            const int dy = ry + y;
                            if (dy >= 0 && dy < m_fb.height() && rx < m_fb.width()) {
                                const int copyW = std::min<int>(rw, m_fb.width() - rx);
                                copyRawBgrxToRgb32(src + static_cast<qsizetype>(y) * rw * 4,
                                                   m_fb.scanLine(dy) + rx * 4,
                                                   copyW);
                            }
                        }
                        m_rfbBuf.remove(0, 12 + bytes);
                        --m_rectsRemaining;
                    } else if (enc == 1) { // CopyRect
                        if (m_rfbBuf.size() < 16) return;
                        const uint16_t sx = readBe16(rh + 12);
                        const uint16_t sy = readBe16(rh + 14);
                        m_rfbBuf.remove(0, 16);
                        if (sx + rw <= m_fb.width() && sy + rhgt <= m_fb.height() &&
                            rx + rw <= m_fb.width() && ry + rhgt <= m_fb.height()) {
                            const QImage patch = m_fb.copy(sx, sy, rw, rhgt);
                            for (int y = 0; y < rhgt; ++y) {
                                std::memcpy(m_fb.scanLine(ry + y) + rx * 4, patch.constScanLine(y),
                                            static_cast<size_t>(rw) * 4);
                            }
                        }
                        --m_rectsRemaining;
                    } else {
                        failAndStop(QStringLiteral("Unsupported VNC encoding %1").arg(enc));
                        return;
                    }
                }
                m_inFbUpdate = false;
                m_firstFrameSent = true;
                emit frameReady(m_fb.copy());
                sendFramebufferUpdateRequest(true);
                continue;
            }

            if (m_rfbBuf.isEmpty()) return;
            const uint8_t msgType = static_cast<uint8_t>(m_rfbBuf[0]);
            if (msgType == 0) { // FramebufferUpdate
                if (m_rfbBuf.size() < 4) return;
                m_rectsRemaining = readBe16(reinterpret_cast<const uchar*>(m_rfbBuf.constData()) + 2);
                m_rfbBuf.remove(0, 4);
                m_inFbUpdate = true;
            } else if (msgType == 1) { // SetColourMapEntries
                if (m_rfbBuf.size() < 6) return;
                const uint16_t n = readBe16(reinterpret_cast<const uchar*>(m_rfbBuf.constData()) + 4);
                if (m_rfbBuf.size() < 6 + static_cast<qsizetype>(n) * 6) return;
                m_rfbBuf.remove(0, 6 + static_cast<qsizetype>(n) * 6);
            } else if (msgType == 2) { // Bell
                m_rfbBuf.remove(0, 1);
            } else if (msgType == 3) { // ServerCutText
                if (m_rfbBuf.size() < 8) return;
                const uint32_t n = readBe32(reinterpret_cast<const uchar*>(m_rfbBuf.constData()) + 4);
                if (m_rfbBuf.size() < static_cast<qsizetype>(8 + n)) return;
                m_rfbBuf.remove(0, static_cast<qsizetype>(8 + n));
            } else {
                failAndStop(QStringLiteral("Unknown VNC message %1").arg(msgType));
                return;
            }
        }
    }
}

void VncClient::sendSetPixelFormatAndEncodings() {
    // SetPixelFormat: 32bpp, depth 24, little-endian, true-color, BGRX (matches QImage::Format_RGB32)
    QByteArray pf(20, '\0');
    auto* p = reinterpret_cast<uchar*>(pf.data());
    p[0] = 0; // SetPixelFormat
    p[4] = 32; // bits-per-pixel
    p[5] = 24; // depth
    p[6] = 0;  // little-endian
    p[7] = 1;  // true-color
    writeBe16(p + 8, 255);  // red-max
    writeBe16(p + 10, 255); // green-max
    writeBe16(p + 12, 255); // blue-max
    p[14] = 16; // red-shift
    p[15] = 8;  // green-shift
    p[16] = 0;  // blue-shift
    writeRfb(pf);

    // SetEncodings: CopyRect(1), Raw(0), DesktopSize(-223)
    QByteArray enc(4 + 3 * 4, '\0');
    auto* e = reinterpret_cast<uchar*>(enc.data());
    e[0] = 2; // SetEncodings
    writeBe16(e + 2, 3);
    writeBe32(e + 4, 1);
    writeBe32(e + 8, 0);
    writeBe32(e + 12, static_cast<uint32_t>(-223));
    writeRfb(enc);
}

void VncClient::sendFramebufferUpdateRequest(bool incremental) {
    if (m_state != State::Running) return;
    QByteArray req(10, '\0');
    auto* p = reinterpret_cast<uchar*>(req.data());
    p[0] = 3; // FramebufferUpdateRequest
    p[1] = incremental ? 1 : 0;
    writeBe16(p + 2, 0);
    writeBe16(p + 4, 0);
    writeBe16(p + 6, static_cast<uint16_t>(m_fb.width()));
    writeBe16(p + 8, static_cast<uint16_t>(m_fb.height()));
    writeRfb(req);
}

void VncClient::sendPointerEvent(int x, int y, uint8_t buttonMask) {
    if (m_state != State::Running) return;
    QByteArray msg(6, '\0');
    auto* p = reinterpret_cast<uchar*>(msg.data());
    p[0] = 5;
    p[1] = buttonMask;
    writeBe16(p + 2, static_cast<uint16_t>(std::clamp(x, 0, std::max(0, m_fb.width() - 1))));
    writeBe16(p + 4, static_cast<uint16_t>(std::clamp(y, 0, std::max(0, m_fb.height() - 1))));
    writeRfb(msg);
}

void VncClient::sendKeyEvent(uint32_t keysym, bool pressed) {
    if (m_state != State::Running || keysym == 0) return;
    // Keys pressed during a paste come after it, and letting go of Shift doesn't disturb it
    if (m_keyTimer.isActive()) {
        m_pendingKeys.append({keysym, pressed});
        return;
    }
    writeKeyEvent(keysym, pressed);
}

void VncClient::writeKeyEvent(uint32_t keysym, bool pressed) {
    QByteArray msg(8, '\0');
    auto* p = reinterpret_cast<uchar*>(msg.data());
    p[0] = 4;
    p[1] = pressed ? 1 : 0;
    writeBe32(p + 4, keysym);
    writeRfb(msg);
}

void VncClient::sendClientCutText(const QString& text) {
    if (m_state != State::Running || text.isEmpty()) return;
    const QByteArray latin1 = text.toLatin1();
    QByteArray msg(8 + latin1.size(), '\0');
    auto* p = reinterpret_cast<uchar*>(msg.data());
    p[0] = 6; // ClientCutText
    writeBe32(p + 4, static_cast<uint32_t>(latin1.size()));
    std::memcpy(p + 8, latin1.constData(), static_cast<size_t>(latin1.size()));
    writeRfb(msg);
}

uint32_t VncClient::unicodeToX11Keysym(char32_t cp) {
    if (cp == '\n' || cp == '\r') return 0xff0d; // Return
    if (cp == '\t') return 0xff09;               // Tab
    if (cp >= 0x20 && cp <= 0x7e) return static_cast<uint32_t>(cp);
    if (cp >= 0xa0 && cp <= 0xff) return static_cast<uint32_t>(cp);
    if (cp >= 0x100 && cp <= 0x10ffff) return 0x01000000u | static_cast<uint32_t>(cp);
    return 0;
}

bool VncClient::needsShift(char32_t cp) {
    // QEMU looks a keysym up on a US layout and presses that one key: '!' alone types 1
    return (cp >= 'A' && cp <= 'Z') ||
           (cp < 0x80 && cp != 0 && std::strchr("~!@#$%^&*()_+{}|:\"<>?", static_cast<int>(cp)));
}

void VncClient::sendTextAsKeys(const QString& text) {
    if (m_state != State::Running || text.isEmpty()) return;
    const QList<uint> ucs4 = text.toUcs4();
    bool prevWasCr = false;
    for (const uint cp : ucs4) {
        if (cp == '\n' && prevWasCr) {
            prevWasCr = false;
            continue;
        }
        prevWasCr = (cp == '\r');
        const uint32_t sym = unicodeToX11Keysym(cp);
        if (sym == 0) continue;
        const bool shift = needsShift(cp);
        if (shift) m_pendingKeys.append({kShiftLeft, true});
        m_pendingKeys.append({sym, true});
        m_pendingKeys.append({sym, false});
        if (shift) m_pendingKeys.append({kShiftLeft, false});
    }
    if (!m_keyTimer.isActive()) sendNextKey();
}

void VncClient::sendNextKey() {
    if (m_pendingKeys.isEmpty()) return;
    const auto [sym, pressed] = m_pendingKeys.takeFirst();
    writeKeyEvent(sym, pressed);
    m_keyTimer.start(kKeyEventMs);
}

void VncClient::copyRawBgrxToRgb32(const uchar* src, uchar* dst, int pixelCount) {
    // QEMU VNC sends 32bpp BGRX with X=0x00, while QImage::Format_RGB32 requires
    // the top byte to be 0xFF (0xFFRRGGBB) so QPainter/QtQuick blits stay opaque.
    for (int i = 0; i < pixelCount; ++i) {
        uint32_t px = 0;
        std::memcpy(&px, src + i * 4, sizeof(px));
        px |= 0xFF000000u;
        std::memcpy(dst + i * 4, &px, sizeof(px));
    }
}

} // namespace omamox
