#pragma once

#include <QList>
#include <QString>
#include <QVariantList>
#include <QVariantMap>

namespace omamox {

struct HostConfig {
    QString id;
    QString name;
    bool isLocal = false;
    QString sshHost;        // Remote SSH host (e.g. "mbu-fd" or "dhh@mbu-fd")
    QString url;            // Legacy remote HTTPS/HTTP URL (kept for backward compatibility)
    QString token;          // Legacy optional Bearer token
    bool useTailscaleSsh = false;

    bool isRemoteSsh() const { return !isLocal && !sshHost.isEmpty(); }
    QVariantMap toVariantMap() const;
};

class HostStore {
public:
    explicit HostStore(const QString& configPath = QString());

    static QString defaultConfigPath();
    static QString discoverLocalSocketPath();
    static QString discoverLocalApiToken();
    static QString defaultLocalTcpUrl();
    static QString deriveDisplayName(const QString& sshHost);

    bool load();
    bool save() const;

    const QList<HostConfig>& hosts() const { return m_hosts; }
    QVariantList hostsVariant() const;

    QString activeHostId() const { return m_activeHostId; }
    HostConfig activeHost() const;
    bool selectHost(const QString& id);

    HostConfig addRemoteHost(const QString& sshHost, const QString& name = QString());
    bool updateHost(const QString& id, const QString& sshHost, const QString& name = QString());
    bool removeHost(const QString& id);

    QString configPath() const { return m_configPath; }
    bool isCorrupt() const { return m_corrupt; }
    QString lastError() const { return m_lastError; }

private:
    void ensureLocalHost();

    QString m_configPath;
    QString m_activeHostId;
    QList<HostConfig> m_hosts;
    bool m_corrupt = false;
    mutable QString m_lastError;
};

} // namespace omamox
