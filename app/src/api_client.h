#pragma once

#include "host_store.h"

#include <QByteArray>
#include <QJsonDocument>
#include <QNetworkAccessManager>
#include <QObject>
#include <QString>
#include <functional>

namespace omamox {

struct ApiResponse {
    int status = 0;
    QByteArray raw;
    QString contentType;
    QJsonDocument json;
    QString error;

    bool ok() const { return error.isEmpty() && status >= 200 && status < 300; }
};

using ApiCallback = std::function<void(const ApiResponse&)>;

class ApiClient : public QObject {
    Q_OBJECT

public:
    explicit ApiClient(QObject* parent = nullptr);
    ~ApiClient() override;

    void setTarget(const HostConfig& host,
                   const QString& socketOverride = QString(),
                   const QString& urlOverride = QString(),
                   const QString& tokenOverride = QString());
    HostConfig target() const { return m_host; }

    void request(const QString& method,
                 const QString& path,
                 const QByteArray& body,
                 ApiCallback callback,
                 int timeoutMs = 15000);

    void get(const QString& path, ApiCallback callback, int timeoutMs = 15000);
    void postJson(const QString& path, const QJsonObject& payload, ApiCallback callback, int timeoutMs = 30000);
    void putJson(const QString& path, const QJsonObject& payload, ApiCallback callback, int timeoutMs = 15000);
    void del(const QString& path, ApiCallback callback, int timeoutMs = 15000);

    // Exposed for unit testing HTTP/1.1 Unix socket response parsing.
    static ApiResponse parseHttpResponse(const QByteArray& wire);
    static QByteArray decodeChunkedBody(const QByteArray& encoded, bool* ok = nullptr);

private:
    void requestUnixSocket(const QString& socketPath,
                           const QString& method,
                           const QString& path,
                           const QByteArray& body,
                           ApiCallback callback,
                           int timeoutMs);

    void requestHttp(const QString& baseUrl,
                     const QString& bearerToken,
                     const QString& method,
                     const QString& path,
                     const QByteArray& body,
                     ApiCallback callback,
                     int timeoutMs);

    HostConfig m_host;
    QString m_resolvedSocketPath;
    QString m_resolvedBaseUrl;
    QString m_resolvedToken;
    bool m_useUnixSocket = false;
    QNetworkAccessManager m_nam;
};

} // namespace omamox
