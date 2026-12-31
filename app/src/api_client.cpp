#include "api_client.h"

#include <QFileInfo>
#include <QJsonObject>
#include <QLocalSocket>
#include <QNetworkReply>
#include <QNetworkRequest>
#include <QPointer>
#include <QTimer>
#include <QUrl>

namespace omamox {

namespace {

QString extractApiError(const QJsonDocument& doc, int status, const QByteArray& raw) {
    if (doc.isObject()) {
        const QString err = doc.object().value(QStringLiteral("error")).toString().trimmed();
        if (!err.isEmpty()) {
            return err;
        }
    }
    const QString text = QString::fromUtf8(raw).trimmed();
    if (!text.isEmpty() && text.size() < 200) {
        return text;
    }
    return QStringLiteral("HTTP %1").arg(status);
}

struct ParsedHttpHeaders {
    qsizetype bodyStart = 0;
    bool chunked = false;
    qsizetype contentLength = -1;
    QString contentType;
};

bool parseHttpHeaders(const QByteArray& wire, ParsedHttpHeaders* out) {
    const qsizetype sep = wire.indexOf("\r\n\r\n");
    if (sep < 0) {
        return false;
    }
    out->bodyStart = sep + 4;
    out->chunked = false;
    out->contentLength = -1;
    out->contentType.clear();

    const QList<QByteArray> lines = wire.left(sep).split('\n');
    for (qsizetype i = 1; i < lines.size(); ++i) {
        const QByteArray line = lines.at(i).trimmed();
        const qsizetype colon = line.indexOf(':');
        if (colon <= 0) {
            continue;
        }
        const QByteArray name = line.left(colon).trimmed().toLower();
        const QByteArray val = line.mid(colon + 1).trimmed();
        if (name == "content-type") {
            out->contentType = QString::fromLatin1(val);
        } else if (name == "transfer-encoding" && val.toLower().contains("chunked")) {
            out->chunked = true;
        } else if (name == "content-length") {
            bool okLen = false;
            const qsizetype n = val.toLongLong(&okLen);
            if (okLen && n >= 0) {
                out->contentLength = n;
            }
        }
    }
    return true;
}

bool isCompleteHttpResponse(const QByteArray& wire) {
    ParsedHttpHeaders hdr;
    if (!parseHttpHeaders(wire, &hdr)) {
        return false;
    }
    if (hdr.chunked) {
        bool ok = false;
        ApiClient::decodeChunkedBody(wire.mid(hdr.bodyStart), &ok);
        return ok;
    }
    if (hdr.contentLength >= 0) {
        return (wire.size() - hdr.bodyStart) >= hdr.contentLength;
    }
    return false;
}

} // namespace

ApiClient::ApiClient(QObject* parent)
    : QObject(parent) {}

ApiClient::~ApiClient() {
    for (QTimer* t : findChildren<QTimer*>()) {
        t->disconnect();
        t->stop();
    }
    for (QLocalSocket* s : findChildren<QLocalSocket*>()) {
        s->disconnect();
        s->abort();
    }
    for (QNetworkReply* r : m_nam.findChildren<QNetworkReply*>()) {
        r->disconnect();
        r->abort();
    }
}

void ApiClient::setTarget(const HostConfig& host,
                          const QString& socketOverride,
                          const QString& urlOverride,
                          const QString& tokenOverride) {
    m_host = host;
    m_resolvedSocketPath.clear();
    m_resolvedBaseUrl.clear();
    m_resolvedToken.clear();
    m_useUnixSocket = false;

    if (!socketOverride.isEmpty()) {
        if (QFileInfo::exists(socketOverride)) {
            m_resolvedSocketPath = socketOverride;
            m_useUnixSocket = true;
        } else if (m_host.isLocal) {
            m_resolvedBaseUrl = m_host.url.isEmpty() ? HostStore::defaultLocalTcpUrl() : m_host.url;
            m_resolvedToken = !m_host.token.isEmpty() ? m_host.token : HostStore::discoverLocalApiToken();
        }
        return;
    }

    if (!urlOverride.isEmpty()) {
        m_resolvedBaseUrl = urlOverride.trimmed();
        m_resolvedToken = tokenOverride.trimmed();
        return;
    }

    if (m_host.isLocal) {
        const QString sock = HostStore::discoverLocalSocketPath();
        if (!sock.isEmpty() && QFileInfo::exists(sock)) {
            m_resolvedSocketPath = sock;
            m_useUnixSocket = true;
        } else {
            m_resolvedBaseUrl = m_host.url.isEmpty() ? HostStore::defaultLocalTcpUrl() : m_host.url;
            m_resolvedToken = !m_host.token.isEmpty() ? m_host.token : HostStore::discoverLocalApiToken();
        }
    } else if (!m_host.isRemoteSsh()) {
        m_resolvedBaseUrl = m_host.url.trimmed();
        m_resolvedToken = m_host.token;
    }
}

void ApiClient::get(const QString& path, ApiCallback callback, int timeoutMs) {
    request(QStringLiteral("GET"), path, QByteArray(), std::move(callback), timeoutMs);
}

void ApiClient::postJson(const QString& path, const QJsonObject& payload, ApiCallback callback, int timeoutMs) {
    const QByteArray body = payload.isEmpty()
        ? QByteArray()
        : QJsonDocument(payload).toJson(QJsonDocument::Compact);
    request(QStringLiteral("POST"), path, body, std::move(callback), timeoutMs);
}

void ApiClient::putJson(const QString& path, const QJsonObject& payload, ApiCallback callback, int timeoutMs) {
    const QByteArray body = QJsonDocument(payload).toJson(QJsonDocument::Compact);
    request(QStringLiteral("PUT"), path, body, std::move(callback), timeoutMs);
}

void ApiClient::del(const QString& path, ApiCallback callback, int timeoutMs) {
    request(QStringLiteral("DELETE"), path, QByteArray(), std::move(callback), timeoutMs);
}

void ApiClient::request(const QString& method,
                        const QString& path,
                        const QByteArray& body,
                        ApiCallback callback,
                        int timeoutMs) {
    if (m_useUnixSocket) {
        requestUnixSocket(m_resolvedSocketPath, method, path, body, std::move(callback), timeoutMs);
        return;
    }

    if (m_resolvedBaseUrl.isEmpty()) {
        ApiResponse resp;
        resp.error = m_host.isRemoteSsh()
            ? QStringLiteral("SSH tunnel is not connected")
            : QStringLiteral("Host URL is empty");
        if (callback) {
            callback(resp);
        }
        return;
    }
    requestHttp(m_resolvedBaseUrl, m_resolvedToken, method, path, body, std::move(callback), timeoutMs);
}

void ApiClient::requestUnixSocket(const QString& socketPath,
                                  const QString& method,
                                  const QString& path,
                                  const QByteArray& body,
                                  ApiCallback callback,
                                  int timeoutMs) {
    auto* sock = new QLocalSocket(this);
    auto* timer = new QTimer(sock);
    timer->setSingleShot(true);

    struct State {
        QByteArray buffer;
        bool finished = false;
        ApiCallback cb;
    };
    auto state = std::make_shared<State>();
    state->cb = std::move(callback);

    auto finish = [sock, timer, state](const ApiResponse& resp) {
        if (state->finished) {
            return;
        }
        state->finished = true;
        timer->stop();
        sock->abort();
        sock->deleteLater();
        if (state->cb) {
            state->cb(resp);
        }
    };

    connect(timer, &QTimer::timeout, sock, [finish]() {
        ApiResponse resp;
        resp.error = QStringLiteral("Daemon request timed out");
        finish(resp);
    });

    connect(sock, &QLocalSocket::connected, sock, [sock, method, path, body]() {
        QByteArray req;
        req.reserve(256 + body.size());
        req.append(method.toUtf8());
        req.append(' ');
        req.append(path.toUtf8());
        req.append(" HTTP/1.1\r\n");
        req.append("Host: localhost\r\n");
        req.append("Accept: application/json, */*\r\n");
        if (!body.isEmpty()) {
            req.append("Content-Type: application/json\r\n");
        }
        req.append("Content-Length: ");
        req.append(QByteArray::number(body.size()));
        req.append("\r\n");
        req.append("Connection: close\r\n\r\n");
        req.append(body);
        sock->write(req);
        sock->flush();
    });

    connect(sock, &QLocalSocket::readyRead, sock, [sock, state, finish]() {
        state->buffer.append(sock->readAll());
        if (!state->finished && isCompleteHttpResponse(state->buffer)) {
            finish(parseHttpResponse(state->buffer));
        }
    });

    connect(sock, &QLocalSocket::disconnected, sock, [sock, state, finish]() {
        if (sock->isOpen() && sock->bytesAvailable() > 0) {
            state->buffer.append(sock->readAll());
        }
        if (state->finished) {
            return;
        }
        finish(parseHttpResponse(state->buffer));
    });

    connect(sock, &QLocalSocket::errorOccurred, sock, [sock, state, finish](QLocalSocket::LocalSocketError err) {
        if (err == QLocalSocket::PeerClosedError) {
            if (sock->isOpen() && sock->bytesAvailable() > 0) {
                state->buffer.append(sock->readAll());
            }
            if (!state->buffer.isEmpty()) {
                finish(parseHttpResponse(state->buffer));
                return;
            }
        }
        ApiResponse resp;
        resp.error = sock->errorString();
        finish(resp);
    });

    timer->start(timeoutMs);
    sock->connectToServer(socketPath);
}

void ApiClient::requestHttp(const QString& baseUrl,
                            const QString& bearerToken,
                            const QString& method,
                            const QString& path,
                            const QByteArray& body,
                            ApiCallback callback,
                            int timeoutMs) {
    QString cleanBase = baseUrl.trimmed();
    while (cleanBase.endsWith(QLatin1Char('/'))) {
        cleanBase.chop(1);
    }
    const QString fullUrl = cleanBase + (path.startsWith(QLatin1Char('/')) ? path : (QLatin1Char('/') + path));
    QNetworkRequest req{QUrl(fullUrl)};
    req.setTransferTimeout(timeoutMs);
    req.setRawHeader("Accept", "application/json, */*");
    if (!body.isEmpty()) {
        req.setHeader(QNetworkRequest::ContentTypeHeader, QStringLiteral("application/json"));
    }
    if (!bearerToken.trimmed().isEmpty()) {
        req.setRawHeader("Authorization", "Bearer " + bearerToken.trimmed().toUtf8());
    }

    QNetworkReply* reply = nullptr;
    if (method == QLatin1String("GET")) {
        reply = m_nam.get(req);
    } else if (method == QLatin1String("POST")) {
        reply = m_nam.post(req, body);
    } else if (method == QLatin1String("PUT")) {
        reply = m_nam.put(req, body);
    } else if (method == QLatin1String("DELETE")) {
        reply = m_nam.deleteResource(req);
    } else {
        reply = m_nam.sendCustomRequest(req, method.toUtf8(), body);
    }

    connect(reply, &QNetworkReply::finished, this, [reply, cb = std::move(callback)]() {
        ApiResponse resp;
        resp.status = reply->attribute(QNetworkRequest::HttpStatusCodeAttribute).toInt();
        resp.contentType = reply->header(QNetworkRequest::ContentTypeHeader).toString();
        resp.raw = reply->readAll();

        QJsonParseError parseErr{};
        if (!resp.raw.isEmpty() && resp.contentType.contains(QStringLiteral("json"), Qt::CaseInsensitive)) {
            resp.json = QJsonDocument::fromJson(resp.raw, &parseErr);
        } else if (!resp.raw.isEmpty() && (resp.raw.trimmed().startsWith('{') || resp.raw.trimmed().startsWith('['))) {
            resp.json = QJsonDocument::fromJson(resp.raw, &parseErr);
        }

        if (reply->error() != QNetworkReply::NoError && resp.status == 0) {
            resp.error = reply->errorString();
        } else if (resp.status < 200 || resp.status >= 300) {
            resp.error = extractApiError(resp.json, resp.status, resp.raw);
        }

        reply->deleteLater();
        if (cb) {
            cb(resp);
        }
    });
}

QByteArray ApiClient::decodeChunkedBody(const QByteArray& encoded, bool* ok) {
    QByteArray out;
    qsizetype pos = 0;
    while (pos < encoded.size()) {
        const qsizetype lineEnd = encoded.indexOf("\r\n", pos);
        if (lineEnd < 0) {
            if (ok) *ok = false;
            return out;
        }
        QByteArray sizeLine = encoded.mid(pos, lineEnd - pos).trimmed();
        const qsizetype semi = sizeLine.indexOf(';');
        if (semi >= 0) {
            sizeLine = sizeLine.left(semi).trimmed();
        }
        bool numOk = false;
        const qsizetype chunkSize = sizeLine.toLongLong(&numOk, 16);
        if (!numOk || chunkSize < 0) {
            if (ok) *ok = false;
            return out;
        }
        pos = lineEnd + 2;
        if (chunkSize == 0) {
            if (ok) *ok = true;
            return out;
        }
        if (chunkSize > encoded.size() - pos) {
            if (ok) *ok = false;
            return out;
        }
        out.append(encoded.mid(pos, chunkSize));
        pos += chunkSize;
        if (encoded.size() - pos >= 2 && encoded.mid(pos, 2) == "\r\n") {
            pos += 2;
        }
    }
    if (ok) *ok = false;
    return out;
}

ApiResponse ApiClient::parseHttpResponse(const QByteArray& wire) {
    ApiResponse resp;
    ParsedHttpHeaders hdr;
    if (!parseHttpHeaders(wire, &hdr)) {
        resp.error = QStringLiteral("Incomplete HTTP response from local daemon");
        return resp;
    }

    const QByteArray headerBlock = wire.left(hdr.bodyStart - 4);
    QByteArray body = wire.mid(hdr.bodyStart);
    const QList<QByteArray> lines = headerBlock.split('\n');
    if (lines.isEmpty()) {
        resp.error = QStringLiteral("Empty HTTP status line");
        return resp;
    }

    const QList<QByteArray> statusParts = lines.first().trimmed().split(' ');
    if (statusParts.size() < 2) {
        resp.error = QStringLiteral("Malformed HTTP status line");
        return resp;
    }
    bool statusOk = false;
    resp.status = statusParts.at(1).toInt(&statusOk);
    if (!statusOk) {
        resp.error = QStringLiteral("Invalid HTTP status code");
        return resp;
    }

    resp.contentType = hdr.contentType;
    if (hdr.chunked) {
        bool okChunk = false;
        body = decodeChunkedBody(body, &okChunk);
        if (!okChunk) {
            resp.error = QStringLiteral("Malformed chunked HTTP body");
            return resp;
        }
    } else if (hdr.contentLength >= 0) {
        if (body.size() < hdr.contentLength) {
            resp.error = QStringLiteral("Incomplete HTTP response body");
            return resp;
        }
        if (body.size() > hdr.contentLength) {
            body.truncate(hdr.contentLength);
        }
    }

    resp.raw = body;
    if (!body.isEmpty() &&
        (resp.contentType.contains(QStringLiteral("json"), Qt::CaseInsensitive) ||
         body.trimmed().startsWith('{') || body.trimmed().startsWith('['))) {
        resp.json = QJsonDocument::fromJson(body);
    }

    if (resp.status < 200 || resp.status >= 300) {
        resp.error = extractApiError(resp.json, resp.status, resp.raw);
    }
    return resp;
}

} // namespace omamox
