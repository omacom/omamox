#include "host_store.h"

#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QSaveFile>
#include <QUuid>
#include <sys/stat.h>
#include <unistd.h>

namespace omamox {

QVariantMap HostConfig::toVariantMap() const {
    QVariantMap m;
    m.insert(QStringLiteral("id"), id);
    m.insert(QStringLiteral("name"), name);
    m.insert(QStringLiteral("isLocal"), isLocal);
    m.insert(QStringLiteral("sshHost"), sshHost);
    m.insert(QStringLiteral("url"), url);
    m.insert(QStringLiteral("hasToken"), !token.isEmpty());
    m.insert(QStringLiteral("token"), token);
    m.insert(QStringLiteral("useTailscaleSsh"), useTailscaleSsh);
    return m;
}

HostStore::HostStore(const QString& configPath)
    : m_configPath(configPath.isEmpty() ? defaultConfigPath() : configPath) {
    load();
}

QString HostStore::defaultConfigPath() {
    const QString xdgConfig = qEnvironmentVariable("XDG_CONFIG_HOME").trimmed();
    const QString base = xdgConfig.isEmpty()
        ? QDir::home().filePath(QStringLiteral(".config"))
        : xdgConfig;
    return QDir(base).filePath(QStringLiteral("omamox/hosts.json"));
}

QString HostStore::discoverLocalSocketPath() {
    const QString omamoxRuntime = qEnvironmentVariable("OMAMOX_RUNTIME_DIR").trimmed();
    if (!omamoxRuntime.isEmpty()) {
        return QDir(omamoxRuntime).filePath(QStringLiteral("omamoxd.sock"));
    }
    const QString xdgRuntime = qEnvironmentVariable("XDG_RUNTIME_DIR").trimmed();
    if (!xdgRuntime.isEmpty()) {
        return QDir(xdgRuntime).filePath(QStringLiteral("omamox/omamoxd.sock"));
    }
    return QStringLiteral("/tmp/omamox-%1/omamoxd.sock").arg(static_cast<qulonglong>(::geteuid()));
}

QString HostStore::discoverLocalApiToken() {
    const QString envTok = qEnvironmentVariable("OMAMOX_TOKEN").trimmed();
    if (!envTok.isEmpty()) {
        return envTok;
    }
    const QString dataDir = qEnvironmentVariable("OMAMOX_DATA_DIR").trimmed();
    const QString base = dataDir.isEmpty()
        ? QDir::home().filePath(QStringLiteral(".local/share/omamox"))
        : dataDir;
    QFile f(QDir(base).filePath(QStringLiteral("keys/api.token")));
    if (f.open(QIODevice::ReadOnly | QIODevice::Text)) {
        return QString::fromUtf8(f.readAll()).trimmed();
    }
    return QString();
}

QString HostStore::defaultLocalTcpUrl() {
    const QString listen = qEnvironmentVariable("OMAMOX_LISTEN").trimmed();
    if (listen.isEmpty()) {
        return QStringLiteral("http://127.0.0.1:8090");
    }
    if (listen.startsWith(QStringLiteral("http://")) || listen.startsWith(QStringLiteral("https://"))) {
        return listen;
    }
    if (listen.startsWith(QLatin1Char(':'))) {
        return QStringLiteral("http://127.0.0.1") + listen;
    }
    if (listen.startsWith(QStringLiteral("0.0.0.0:"))) {
        return QStringLiteral("http://127.0.0.1:") + listen.mid(8);
    }
    return QStringLiteral("http://") + listen;
}

QString HostStore::deriveDisplayName(const QString& sshHost) {
    const QString trimmed = sshHost.trimmed();
    const qsizetype at = trimmed.lastIndexOf(QLatin1Char('@'));
    if (at >= 0 && at + 1 < trimmed.size()) {
        return trimmed.mid(at + 1);
    }
    return trimmed;
}

void HostStore::ensureLocalHost() {
    for (auto& h : m_hosts) {
        if (h.isLocal || h.id == QLatin1String("local")) {
            h.id = QStringLiteral("local");
            h.isLocal = true;
            if (h.name.trimmed().isEmpty()) {
                h.name = QStringLiteral("Local");
            }
            if (m_activeHostId.isEmpty()) {
                m_activeHostId = h.id;
            }
            return;
        }
    }
    HostConfig local;
    local.id = QStringLiteral("local");
    local.name = QStringLiteral("Local");
    local.isLocal = true;
    m_hosts.prepend(local);
    if (m_activeHostId.isEmpty()) {
        m_activeHostId = local.id;
    }
}

bool HostStore::load() {
    m_hosts.clear();
    m_activeHostId.clear();
    m_corrupt = false;
    m_lastError.clear();

    QFile file(m_configPath);
    if (file.open(QIODevice::ReadOnly)) {
        const QByteArray raw = file.readAll();
        file.close();
        if (!raw.trimmed().isEmpty()) {
            QJsonParseError parseErr{};
            const QJsonDocument doc = QJsonDocument::fromJson(raw, &parseErr);
            if (parseErr.error != QJsonParseError::NoError || (!doc.isObject() && !doc.isArray())) {
                m_corrupt = true;
                m_lastError = QStringLiteral("Corrupt hosts.json (%1); saving disabled to preserve existing file")
                    .arg(parseErr.error != QJsonParseError::NoError ? parseErr.errorString() : QStringLiteral("unexpected JSON root"));
                ensureLocalHost();
                m_activeHostId = m_hosts.first().id;
                return false;
            }
            QJsonArray arr;
            if (doc.isObject()) {
                const QJsonObject root = doc.object();
                m_activeHostId = root.value(QStringLiteral("active_host_id")).toString();
                arr = root.value(QStringLiteral("hosts")).toArray();
            } else {
                arr = doc.array();
            }
            for (const QJsonValue& val : arr) {
                if (!val.isObject()) {
                    continue;
                }
                const QJsonObject obj = val.toObject();
                HostConfig h;
                h.id = obj.value(QStringLiteral("id")).toString().trimmed();
                h.name = obj.value(QStringLiteral("name")).toString().trimmed();
                h.isLocal = obj.value(QStringLiteral("is_local")).toBool(h.id == QLatin1String("local"));
                h.sshHost = obj.value(QStringLiteral("ssh_host")).toString().trimmed();
                h.url = obj.value(QStringLiteral("url")).toString().trimmed();
                h.token = obj.value(QStringLiteral("token")).toString().trimmed();
                h.useTailscaleSsh = obj.value(QStringLiteral("use_tailscale_ssh")).toBool(false);
                if (h.id.isEmpty()) {
                    h.id = h.isLocal ? QStringLiteral("local") : QUuid::createUuid().toString(QUuid::WithoutBraces);
                }
                if (h.name.isEmpty()) {
                    if (h.isLocal) {
                        h.name = QStringLiteral("Local");
                    } else if (!h.sshHost.isEmpty()) {
                        h.name = deriveDisplayName(h.sshHost);
                    } else {
                        h.name = h.url;
                    }
                }
                if (m_activeHostId.isEmpty() && obj.value(QStringLiteral("default")).toBool(false)) {
                    m_activeHostId = h.id;
                }
                m_hosts.append(h);
            }
        }
    }

    ensureLocalHost();
    if (!selectHost(m_activeHostId)) {
        m_activeHostId = m_hosts.first().id;
    }
    return true;
}

bool HostStore::save() const {
    if (m_corrupt) {
        m_lastError = QStringLiteral("Refusing to overwrite corrupt hosts.json; repair or remove %1").arg(m_configPath);
        return false;
    }
    m_lastError.clear();

    const QFileInfo fi(m_configPath);
    QDir dir = fi.dir();
    if (!dir.exists()) {
        if (!dir.mkpath(QStringLiteral("."))) {
            m_lastError = QStringLiteral("Failed to create config directory %1").arg(dir.absolutePath());
            return false;
        }
    }

    QJsonArray arr;
    for (const HostConfig& h : m_hosts) {
        QJsonObject obj;
        obj.insert(QStringLiteral("id"), h.id);
        obj.insert(QStringLiteral("name"), h.name);
        obj.insert(QStringLiteral("is_local"), h.isLocal);
        if (!h.sshHost.isEmpty()) {
            obj.insert(QStringLiteral("ssh_host"), h.sshHost);
        }
        if (!h.url.isEmpty()) {
            obj.insert(QStringLiteral("url"), h.url);
        }
        if (!h.token.isEmpty()) {
            obj.insert(QStringLiteral("token"), h.token);
        }
        if (h.useTailscaleSsh) {
            obj.insert(QStringLiteral("use_tailscale_ssh"), true);
        }
        arr.append(obj);
    }

    QJsonObject root;
    root.insert(QStringLiteral("active_host_id"), m_activeHostId);
    root.insert(QStringLiteral("hosts"), arr);

    const QByteArray payload = QJsonDocument(root).toJson(QJsonDocument::Indented);

    QSaveFile out(m_configPath);
    if (!out.open(QIODevice::WriteOnly | QIODevice::Truncate)) {
        m_lastError = QStringLiteral("Failed to open %1: %2").arg(m_configPath, out.errorString());
        return false;
    }
    if (out.write(payload) != payload.size()) {
        m_lastError = QStringLiteral("Failed to write %1: %2").arg(m_configPath, out.errorString());
        out.cancelWriting();
        return false;
    }
    if (!out.commit()) {
        m_lastError = QStringLiteral("Failed to commit %1: %2").arg(m_configPath, out.errorString());
        return false;
    }
    ::chmod(m_configPath.toLocal8Bit().constData(), 0600);
    return true;
}

QVariantList HostStore::hostsVariant() const {
    QVariantList out;
    out.reserve(m_hosts.size());
    for (const HostConfig& h : m_hosts) {
        out.append(h.toVariantMap());
    }
    return out;
}

HostConfig HostStore::activeHost() const {
    for (const HostConfig& h : m_hosts) {
        if (h.id == m_activeHostId) {
            return h;
        }
    }
    return m_hosts.isEmpty() ? HostConfig{QStringLiteral("local"), QStringLiteral("Local"), true, {}, {}, {}, false} : m_hosts.first();
}

bool HostStore::selectHost(const QString& id) {
    for (const HostConfig& h : m_hosts) {
        if (h.id == id) {
            m_activeHostId = id;
            return true;
        }
    }
    return false;
}

HostConfig HostStore::addRemoteHost(const QString& sshHost, const QString& name) {
    const QString target = sshHost.trimmed();
    HostConfig h;
    h.id = QUuid::createUuid().toString(QUuid::WithoutBraces);
    h.isLocal = false;
    h.sshHost = target;
    h.name = name.trimmed().isEmpty() ? deriveDisplayName(target) : name.trimmed();
    m_hosts.append(h);
    save();
    return h;
}

bool HostStore::updateHost(const QString& id, const QString& sshHost, const QString& name) {
    const QString target = sshHost.trimmed();
    for (HostConfig& h : m_hosts) {
        if (h.id == id) {
            if (!h.isLocal) {
                if (!target.isEmpty()) {
                    h.sshHost = target;
                    h.url.clear();
                    h.token.clear();
                    h.useTailscaleSsh = false;
                }
                h.name = name.trimmed().isEmpty()
                    ? (!h.sshHost.isEmpty() ? deriveDisplayName(h.sshHost) : h.url)
                    : name.trimmed();
            } else if (!name.trimmed().isEmpty()) {
                h.name = name.trimmed();
            }
            save();
            return true;
        }
    }
    return false;
}

bool HostStore::removeHost(const QString& id) {
    for (int i = 0; i < m_hosts.size(); ++i) {
        if (m_hosts[i].id == id && !m_hosts[i].isLocal) {
            m_hosts.removeAt(i);
            if (m_activeHostId == id) {
                m_activeHostId = QStringLiteral("local");
            }
            save();
            return true;
        }
    }
    return false;
}

} // namespace omamox
