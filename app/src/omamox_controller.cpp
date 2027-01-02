#include "omamox_controller.h"

#include <QClipboard>
#include <QCoreApplication>
#include <QDateTime>
#include <QDir>
#include <QEvent>
#include <QFile>
#include <QFileInfo>
#include <QGuiApplication>
#include <QHostAddress>
#include <QKeyEvent>
#include <QJsonArray>
#include <QJsonObject>
#include <QProcess>
#include <QRegularExpression>
#include <QStandardPaths>
#include <QTcpServer>
#include <QTcpSocket>
#include <QUrl>
#include <algorithm>
#include <memory>
#include <utility>

namespace omamox {

namespace {

QVariantList defaultPresetsList() {
    auto mk = [](const QString& name, const QString& desc, int vcpus, int memMb, int diskGb) {
        QVariantMap m;
        m.insert(QStringLiteral("name"), name);
        m.insert(QStringLiteral("description"), desc);
        m.insert(QStringLiteral("vcpus"), vcpus);
        m.insert(QStringLiteral("memory_mb"), memMb);
        m.insert(QStringLiteral("disk_gb"), diskGb);
        return m;
    };
    return {
        mk(QStringLiteral("nano"), QStringLiteral("1 vCPU · 1 GB RAM · 20 GB"), 1, 1024, 20),
        mk(QStringLiteral("small"), QStringLiteral("2 vCPU · 2 GB RAM · 30 GB"), 2, 2048, 30),
        mk(QStringLiteral("medium"), QStringLiteral("4 vCPU · 4 GB RAM · 50 GB"), 4, 4096, 50),
        mk(QStringLiteral("large"), QStringLiteral("8 vCPU · 8 GB RAM · 100 GB"), 8, 8192, 100),
    };
}

QVariantMap defaultHostDefaults() {
    QVariantMap m;
    m.insert(QStringLiteral("isolate_network"), false);
    m.insert(QStringLiteral("pure_tailscale_ssh"), false);
    m.insert(QStringLiteral("tailscale_accept_routes"), true);
    m.insert(QStringLiteral("default_cloud_init"), QString());
    return m;
}

int vmStateSortRank(const QString& state) {
    if (state == QLatin1String("running")) return 0;
    if (state == QLatin1String("starting")) return 1;
    if (state == QLatin1String("paused")) return 2;
    if (state == QLatin1String("stopping")) return 3;
    if (state == QLatin1String("error")) return 4;
    return 5;
}

QString urlEncodeSegment(const QString& segment) {
    return QString::fromUtf8(QUrl::toPercentEncoding(segment));
}

bool isValidSshHost(const QString& sshHost) {
    if (sshHost.isEmpty() || sshHost.startsWith(QLatin1Char('-'))) {
        return false;
    }
    for (const QChar c : sshHost) {
        if (c.isSpace() || c.unicode() < 0x20) {
            return false;
        }
    }
    return true;
}

QString shellArg(const QString& s) {
    static const QRegularExpression safeRe(QStringLiteral("^[A-Za-z0-9._:@/-]+$"));
    if (safeRe.match(s).hasMatch()) {
        return s;
    }
    QString quoted = s;
    quoted.replace(QLatin1Char('\''), QStringLiteral("'\\''"));
    return QLatin1Char('\'') + quoted + QLatin1Char('\'');
}

QString makeTunnelSocketPath(quint64 tunnelGen) {
    const QString name = QStringLiteral("omamox-ssh-%1-%2.sock")
        .arg(QCoreApplication::applicationPid())
        .arg(tunnelGen);
    const QString xdg = qEnvironmentVariable("XDG_RUNTIME_DIR").trimmed();
    if (!xdg.isEmpty() && QFileInfo(xdg).isDir()) {
        const QString candidate = QDir(xdg).filePath(name);
        if (candidate.toUtf8().size() < 100) {
            return candidate;
        }
    }
    return QDir::temp().filePath(name);
}

QString summarizeSshError(const QString& sshHost, const QByteArray& stderrBytes, const QString& fallback) {
    const QString text = QString::fromUtf8(stderrBytes);
    QString detail;
    const QStringList lines = text.split(QLatin1Char('\n'), Qt::SkipEmptyParts);
    for (qsizetype i = lines.size() - 1; i >= 0; --i) {
        const QString line = lines.at(i).trimmed();
        if (line.isEmpty() || line.startsWith(QStringLiteral("Warning: Permanently added"))) {
            continue;
        }
        detail = line;
        break;
    }
    if (detail.isEmpty()) {
        return fallback;
    }
    if (detail.size() > 180) {
        detail = detail.left(180) + QStringLiteral("…");
    }
    return QStringLiteral("SSH to %1 failed: %2").arg(sshHost, detail);
}

} // namespace

OmamoxController::OmamoxController(const QString& hostsConfigPath, bool autoStartPolling, QObject* parent)
    : QObject(parent)
    , m_hostStore(hostsConfigPath)
    , m_presets(defaultPresetsList())
    , m_defaults(defaultHostDefaults()) {
    applyTargetHost();

    m_pollTimer.setInterval(3000);
    connect(&m_pollTimer, &QTimer::timeout, this, &OmamoxController::pollTick);

    m_toastTimer.setSingleShot(true);
    m_toastTimer.setInterval(4200);
    connect(&m_toastTimer, &QTimer::timeout, this, &OmamoxController::clearToast);

    m_tunnelReadyTimer.setInterval(80);
    connect(&m_tunnelReadyTimer, &QTimer::timeout, this, [this]() {
        checkSshTunnelReady(m_generation, m_tunnelGen);
    });

    if (m_hostStore.isCorrupt()) {
        showToast(m_hostStore.lastError(), true);
    }

    if (auto* guiApp = qApp) {
        guiApp->installEventFilter(this);
    }

    if (autoStartPolling) {
        refreshAll();
        m_pollTimer.start();
    }
}

OmamoxController::~OmamoxController() {
    stopSshTunnel(/*syncWait=*/true);
}

bool OmamoxController::eventFilter(QObject* watched, QEvent* event) {
    const QEvent::Type t = event->type();
    if (t == QEvent::KeyPress || t == QEvent::KeyRelease) {
        auto* ke = static_cast<QKeyEvent*>(event);
        bool held = (ke->modifiers() & Qt::AltModifier) != 0;
        if (ke->key() == Qt::Key_Alt) {
            held = (t == QEvent::KeyPress);
        }
        if (held != m_altHeld) {
            m_altHeld = held;
            emit altHeldChanged();
        }
    } else if (t == QEvent::ApplicationDeactivate || t == QEvent::WindowDeactivate) {
        if (m_altHeld) {
            m_altHeld = false;
            emit altHeldChanged();
        }
    }
    return QObject::eventFilter(watched, event);
}

void OmamoxController::applyTargetHost() {
    const HostConfig host = m_hostStore.activeHost();
    if (!host.isRemoteSsh()) {
        stopSshTunnel(false);
    }
    m_api.setTarget(host);
}

void OmamoxController::setSshProgram(const QString& program) {
    m_sshProgram = program.trimmed().isEmpty() ? QStringLiteral("ssh") : program.trimmed();
}

void OmamoxController::stopSshTunnel(bool syncWait) {
    ++m_tunnelGen;
    m_tunnelReadyTimer.stop();
    m_tunnelReadyChecks = 0;
    m_tunnelTcpProbeInFlight = false;
    m_tunnelState = TunnelState::Idle;
    m_tunnelSshHost.clear();
    m_tunnelTcpPort = 0;
    m_tunnelTcpToken.clear();
    m_tunnelStderr.clear();

    const QString oldSock = std::exchange(m_tunnelLocalSockPath, QString());
    if (!oldSock.isEmpty()) {
        QFile::remove(oldSock);
    }

    QProcess* p = std::exchange(m_sshProc, nullptr);
    if (!p) return;
    p->disconnect();
    if (p->state() != QProcess::NotRunning) {
        p->terminate();
        if (syncWait) {
            if (!p->waitForFinished(300)) {
                p->kill();
                p->waitForFinished(300);
            }
            if (!oldSock.isEmpty()) QFile::remove(oldSock);
            delete p;
            return;
        }
        QObject::connect(p, &QProcess::finished, p, [p, oldSock]() {
            if (!oldSock.isEmpty()) QFile::remove(oldSock);
            p->deleteLater();
        });
        QTimer::singleShot(500, p, [p]() {
            if (p->state() != QProcess::NotRunning) p->kill();
        });
        return;
    }
    if (syncWait) delete p;
    else p->deleteLater();
}

void OmamoxController::failSshTunnel(quint64 gen, const QString& message) {
    if (gen != m_generation) return;
    stopSshTunnel(false);
    m_tunnelState = TunnelState::Failed;
    m_hostPollInFlight = false;
    setLoading(false);
    const bool changed = m_connected || m_connectionError != message;
    m_connected = false;
    m_connectionError = message;
    if (changed) {
        emit connectionChanged();
    }
}

void OmamoxController::startSshTunnel(const HostConfig& host, quint64 gen) {
    stopSshTunnel(false);
    if (!isValidSshHost(host.sshHost)) {
        failSshTunnel(gen, QStringLiteral("Invalid SSH host: %1").arg(host.sshHost));
        return;
    }

    const quint64 tunnelGen = m_tunnelGen;
    m_tunnelState = TunnelState::Probing;
    m_tunnelSshHost = host.sshHost;
    m_api.setTarget(host);

    setLoading(true);
    const QString connectingMsg = QStringLiteral("Connecting over SSH to %1…").arg(host.sshHost);
    if (m_connected || m_connectionError != connectingMsg) {
        m_connected = false;
        m_connectionError = connectingMsg;
        emit connectionChanged();
    }

    auto* probe = new QProcess(this);
    m_sshProc = probe;

    static const QString probeScript = QStringLiteral(
        "if [ -S \"${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/omamox/omamoxd.sock\" ]; then "
        "printf \"sock:%s\\n\" \"${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/omamox/omamoxd.sock\"; "
        "elif [ -S /run/omamox/omamoxd.sock ]; then "
        "printf \"sock:/run/omamox/omamoxd.sock\\n\"; "
        "else printf \"tcp:%s\\n\" \"$(cat \"${OMAMOX_DATA_DIR:-$HOME/.local/share/omamox}/keys/api.token\" 2>/dev/null || true)\"; fi");

    connect(probe, &QProcess::finished, this, [this, probe, host, gen, tunnelGen](int exitCode, QProcess::ExitStatus status) {
        const QByteArray stdoutBytes = probe->readAllStandardOutput();
        const QByteArray stderrBytes = probe->readAllStandardError();
        if (probe == m_sshProc) m_sshProc = nullptr;
        probe->deleteLater();
        if (tunnelGen != m_tunnelGen) return;

        if (status != QProcess::NormalExit || exitCode != 0) {
            failSshTunnel(gen, summarizeSshError(
                host.sshHost, stderrBytes,
                QStringLiteral("SSH probe to %1 failed (exit %2)").arg(host.sshHost).arg(exitCode)));
            return;
        }

        const QStringList lines = QString::fromUtf8(stdoutBytes).split(QLatin1Char('\n'), Qt::SkipEmptyParts);
        for (qsizetype i = lines.size() - 1; i >= 0; --i) {
            const QString line = lines.at(i).trimmed();
            if (line.startsWith(QStringLiteral("sock:"))) {
                const QString remoteSock = line.mid(5).trimmed();
                if (!remoteSock.isEmpty()) {
                    m_tunnelLocalSockPath = makeTunnelSocketPath(tunnelGen);
                    QFile::remove(m_tunnelLocalSockPath);
                    launchSshTunnelProcess(
                        host,
                        QStringLiteral("%1:%2").arg(m_tunnelLocalSockPath, remoteSock),
                        {QStringLiteral("-o"), QStringLiteral("StreamLocalBindUnlink=yes")},
                        gen,
                        tunnelGen);
                    return;
                }
            }
            if (line.startsWith(QStringLiteral("tcp:"))) {
                QTcpServer portPicker;
                if (!portPicker.listen(QHostAddress::LocalHost, 0)) {
                    failSshTunnel(gen, QStringLiteral("Failed to allocate local TCP port for SSH tunnel"));
                    return;
                }
                m_tunnelTcpPort = portPicker.serverPort();
                m_tunnelTcpToken = line.mid(4).trimmed();
                portPicker.close();
                launchSshTunnelProcess(
                    host,
                    QStringLiteral("127.0.0.1:%1:127.0.0.1:8090").arg(m_tunnelTcpPort),
                    {},
                    gen,
                    tunnelGen);
                return;
            }
        }

        failSshTunnel(gen, summarizeSshError(
            host.sshHost, stderrBytes,
            QStringLiteral("Unexpected SSH probe response from %1").arg(host.sshHost)));
    });

    connect(probe, &QProcess::errorOccurred, this, [this, probe, host, gen, tunnelGen](QProcess::ProcessError err) {
        if (err != QProcess::FailedToStart) return;
        if (probe == m_sshProc) m_sshProc = nullptr;
        const QString errStr = probe->errorString();
        probe->deleteLater();
        if (tunnelGen != m_tunnelGen) return;
        failSshTunnel(gen, QStringLiteral("Failed to launch ssh for %1: %2").arg(host.sshHost, errStr));
    });

    probe->start(m_sshProgram, {
        QStringLiteral("-T"),
        QStringLiteral("-o"), QStringLiteral("BatchMode=yes"),
        QStringLiteral("-o"), QStringLiteral("ConnectTimeout=6"),
        QStringLiteral("-o"), QStringLiteral("StrictHostKeyChecking=accept-new"),
        host.sshHost,
        probeScript,
    });
}

void OmamoxController::launchSshTunnelProcess(const HostConfig& host,
                                              const QString& forwardSpec,
                                              const QStringList& extraArgs,
                                              quint64 gen,
                                              quint64 tunnelGen) {
    QStringList args{
        QStringLiteral("-N"),
        QStringLiteral("-o"), QStringLiteral("BatchMode=yes"),
        QStringLiteral("-o"), QStringLiteral("ConnectTimeout=6"),
        QStringLiteral("-o"), QStringLiteral("ServerAliveInterval=15"),
        QStringLiteral("-o"), QStringLiteral("ExitOnForwardFailure=yes"),
    };
    args.append(extraArgs);
    args << QStringLiteral("-L") << forwardSpec << host.sshHost;

    auto* proc = new QProcess(this);
    m_sshProc = proc;
    m_tunnelState = TunnelState::Connecting;
    m_tunnelReadyChecks = 0;
    m_tunnelTcpProbeInFlight = false;
    m_tunnelStderr.clear();

    connect(proc, &QProcess::readyReadStandardError, this, [this, proc, tunnelGen]() {
        if (tunnelGen != m_tunnelGen) return;
        m_tunnelStderr += proc->readAllStandardError();
        if (m_tunnelStderr.size() > 4096) {
            m_tunnelStderr = m_tunnelStderr.right(4096);
        }
    });

    connect(proc, &QProcess::finished, this, [this, proc, host, gen, tunnelGen](int exitCode, QProcess::ExitStatus status) {
        m_tunnelStderr += proc->readAllStandardError();
        if (proc == m_sshProc) m_sshProc = nullptr;
        proc->deleteLater();
        if (tunnelGen != m_tunnelGen) return;
        const QString fallback = (status == QProcess::NormalExit && exitCode == 0)
            ? QStringLiteral("SSH tunnel to %1 closed").arg(host.sshHost)
            : QStringLiteral("SSH tunnel to %1 failed (exit %2)").arg(host.sshHost).arg(exitCode);
        failSshTunnel(gen, summarizeSshError(host.sshHost, m_tunnelStderr, fallback));
    });

    connect(proc, &QProcess::errorOccurred, this, [this, proc, host, gen, tunnelGen](QProcess::ProcessError err) {
        if (err != QProcess::FailedToStart) return;
        if (proc == m_sshProc) m_sshProc = nullptr;
        const QString errStr = proc->errorString();
        proc->deleteLater();
        if (tunnelGen != m_tunnelGen) return;
        failSshTunnel(gen, QStringLiteral("Failed to launch ssh tunnel to %1: %2").arg(host.sshHost, errStr));
    });

    proc->start(m_sshProgram, args);
    m_tunnelReadyTimer.start();
}

void OmamoxController::checkSshTunnelReady(quint64 gen, quint64 tunnelGen) {
    if (tunnelGen != m_tunnelGen || m_tunnelState != TunnelState::Connecting) {
        m_tunnelReadyTimer.stop();
        return;
    }

    if (++m_tunnelReadyChecks > 100) {
        failSshTunnel(gen, QStringLiteral("Timed out waiting for SSH tunnel to %1").arg(m_tunnelSshHost));
        return;
    }

    if (!m_tunnelLocalSockPath.isEmpty()) {
        if (QFileInfo::exists(m_tunnelLocalSockPath)) {
            m_tunnelReadyTimer.stop();
            m_tunnelState = TunnelState::Ready;
            m_api.setTarget(m_hostStore.activeHost(), m_tunnelLocalSockPath);
            fetchAllForTarget(gen);
        }
        return;
    }

    if (m_tunnelTcpPort != 0 && !m_tunnelTcpProbeInFlight) {
        m_tunnelTcpProbeInFlight = true;
        auto* probe = new QTcpSocket(this);
        connect(probe, &QTcpSocket::connected, this, [this, probe, gen, tunnelGen]() {
            probe->abort();
            probe->deleteLater();
            if (tunnelGen != m_tunnelGen || m_tunnelState != TunnelState::Connecting) return;
            m_tunnelTcpProbeInFlight = false;
            m_tunnelReadyTimer.stop();
            m_tunnelState = TunnelState::Ready;
            m_api.setTarget(m_hostStore.activeHost(),
                            QString(),
                            QStringLiteral("http://127.0.0.1:%1").arg(m_tunnelTcpPort),
                            m_tunnelTcpToken);
            fetchAllForTarget(gen);
        });
        connect(probe, &QTcpSocket::errorOccurred, this, [this, probe, tunnelGen](QAbstractSocket::SocketError) {
            probe->deleteLater();
            if (tunnelGen == m_tunnelGen) m_tunnelTcpProbeInFlight = false;
        });
        probe->connectToHost(QHostAddress::LocalHost, m_tunnelTcpPort);
    }
}

void OmamoxController::selectHost(const QString& id) {
    if (id == m_hostStore.activeHostId()) {
        return;
    }
    if (!m_hostStore.selectHost(id)) {
        return;
    }
    if (!m_hostStore.save()) {
        showToast(m_hostStore.lastError(), true);
    }

    ++m_generation;
    stopSshTunnel(false);
    applyTargetHost();

    m_hostPollInFlight = false;
    clearBusy();
    m_connected = false;
    m_connectionError.clear();
    m_hostInfo.clear();
    m_vms.clear();
    m_selectedVmName.clear();
    m_snapshots.clear();
    m_images.clear();
    m_imageUpdate.clear();
    m_pullActive = false;
    m_pullJobId.clear();
    m_pullName.clear();
    m_pullPercent = 0.0;
    m_pullBytesDone = 0.0;
    m_pullBytesTotal = 0.0;
    m_pullError.clear();
    m_recipes.clear();
    m_pool.clear();
    m_defaults = defaultHostDefaults();
    m_defaultsSupported = true;
    m_recording = false;
    m_recordingPath.clear();

    emit hostsChanged();
    emit connectionChanged();
    emit hostInfoChanged();
    emit vmsChanged();
    emit selectedVmChanged();
    emit snapshotsChanged();
    emit imagesChanged();
    emit imageUpdateChanged();
    emit pullChanged();
    emit recipesChanged();
    emit poolChanged();
    emit defaultsChanged();
    emit recordingChanged();

    refreshAll();
}

void OmamoxController::addHost(const QString& sshHost, const QString& name) {
    const QString cleanHost = sshHost.trimmed();
    if (!isValidSshHost(cleanHost)) {
        showToast(QStringLiteral("Enter a valid SSH host (e.g. mbu-fd or user@host)"), true);
        return;
    }
    const HostConfig added = m_hostStore.addRemoteHost(cleanHost, name);
    emit hostsChanged();
    if (!m_hostStore.lastError().isEmpty()) {
        showToast(m_hostStore.lastError(), true);
    } else {
        showToast(QStringLiteral("Added host %1").arg(added.name));
    }
    selectHost(added.id);
}

void OmamoxController::updateHost(const QString& id, const QString& sshHost, const QString& name) {
    const QString cleanHost = sshHost.trimmed();
    if (!cleanHost.isEmpty() && !isValidSshHost(cleanHost)) {
        showToast(QStringLiteral("Enter a valid SSH host (e.g. mbu-fd or user@host)"), true);
        return;
    }
    if (!m_hostStore.updateHost(id, cleanHost, name)) {
        showToast(QStringLiteral("Host not found"), true);
        return;
    }
    emit hostsChanged();
    QString savedName = name.trimmed();
    for (const HostConfig& h : m_hostStore.hosts()) {
        if (h.id == id) {
            savedName = h.name;
            break;
        }
    }
    if (id == m_hostStore.activeHostId()) {
        ++m_generation;
        stopSshTunnel(false);
        m_hostPollInFlight = false;
        m_connected = false;
        m_connectionError.clear();
        emit connectionChanged();
        applyTargetHost();
        refreshAll();
    }
    if (!m_hostStore.lastError().isEmpty()) {
        showToast(m_hostStore.lastError(), true);
    } else {
        showToast(QStringLiteral("Saved host %1").arg(savedName));
    }
}

void OmamoxController::removeHost(const QString& id) {
    const bool wasActive = (id == m_hostStore.activeHostId());
    if (!m_hostStore.removeHost(id)) {
        showToast(QStringLiteral("Cannot remove local host"), true);
        return;
    }
    emit hostsChanged();
    if (!m_hostStore.lastError().isEmpty()) {
        showToast(m_hostStore.lastError(), true);
    } else {
        showToast(QStringLiteral("Removed host"));
    }
    if (wasActive) {
        ++m_generation;
        stopSshTunnel(false);
        applyTargetHost();
        m_hostPollInFlight = false;
        clearBusy();
        m_connected = false;
        m_connectionError.clear();
        m_selectedVmName.clear();
        emit connectionChanged();
        emit selectedVmChanged();
        refreshAll();
    }
}

void OmamoxController::refreshAll() {
    const HostConfig host = m_hostStore.activeHost();
    const quint64 gen = m_generation;
    if (host.isRemoteSsh()) {
        if ((m_tunnelState == TunnelState::Probing || m_tunnelState == TunnelState::Connecting) &&
            m_tunnelSshHost == host.sshHost) {
            return;
        }
        const bool tunnelHealthy = m_tunnelState == TunnelState::Ready
            && m_connected
            && m_tunnelSshHost == host.sshHost
            && m_sshProc != nullptr
            && m_sshProc->state() == QProcess::Running;
        if (!tunnelHealthy) {
            startSshTunnel(host, gen);
            return;
        }
    } else if (!m_connected) {
        applyTargetHost();
    }
    fetchAllForTarget(gen);
}

void OmamoxController::fetchAllForTarget(quint64 gen) {
    setLoading(true);

    fetchHostInfo(gen);
    fetchVms(gen);
    fetchImages(gen);
    fetchImageUpdate(gen, false);
    fetchPulls(gen);
    fetchPresets(gen);
    fetchRecipes(gen);
    fetchPool(gen);
    fetchDefaults(gen);
    if (!m_selectedVmName.isEmpty()) {
        refreshSnapshots(m_selectedVmName);
        refreshRecordStatus(m_selectedVmName);
    }
}

void OmamoxController::refreshImages() {
    fetchImages(m_generation);
}

void OmamoxController::pollTick() {
    if (m_hostPollInFlight) {
        return;
    }
    if (m_hostStore.activeHost().isRemoteSsh() && m_tunnelState != TunnelState::Ready) {
        return;
    }
    const quint64 gen = m_generation;
    fetchHostInfo(gen);
    fetchVms(gen);
    fetchImages(gen);
    fetchPool(gen);
    if (m_pullActive) {
        fetchPulls(gen);
    }
    if (!m_selectedVmName.isEmpty()) {
        refreshRecordStatus(m_selectedVmName);
    }
}

void OmamoxController::fetchHostInfo(quint64 gen) {
    m_hostPollInFlight = true;
    m_api.get(QStringLiteral("/api/v1/host"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        m_hostPollInFlight = false;
        setLoading(false);

        if (!resp.ok() || !resp.json.isObject()) {
            const bool shouldAutoStart = resp.status == 0
                && m_hostStore.activeHost().isLocal
                && !m_localDaemonStartAttempted
                && !m_localDaemonStartInFlight;
            if (shouldAutoStart) {
                tryAutoStartLocalDaemon(gen);
            }
            const QString err = m_localDaemonStartInFlight
                ? QStringLiteral("Starting local omamox daemon…")
                : (resp.error.isEmpty() ? QStringLiteral("Unable to reach daemon") : resp.error);
            const bool changed = m_connected || m_connectionError != err;
            m_connected = false;
            m_connectionError = err;
            if (changed) emit connectionChanged();
            return;
        }
        const bool connChanged = !m_connected || !m_connectionError.isEmpty();
        m_connected = true;
        m_connectionError.clear();
        if (connChanged) emit connectionChanged();

        const QVariantMap info = resp.json.object().toVariantMap();
        if (info != m_hostInfo) {
            m_hostInfo = info;
            emit hostInfoChanged();
        }
    });
}

void OmamoxController::fetchVms(quint64 gen) {
    m_api.get(QStringLiteral("/api/v1/vms"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok() || !resp.json.isArray()) return;

        QVariantList list;
        const QJsonArray arr = resp.json.array();
        for (const QJsonValue& v : arr) {
            if (!v.isObject()) continue;
            const QVariantMap vm = v.toObject().toVariantMap();
            if (vm.value(QStringLiteral("pool_standby")).toBool()) {
                continue;
            }
            list.append(vm);
        }

        std::sort(list.begin(), list.end(), [](const QVariant& a, const QVariant& b) {
            const QVariantMap ma = a.toMap();
            const QVariantMap mb = b.toMap();
            const int ra = vmStateSortRank(ma.value(QStringLiteral("state")).toString());
            const int rb = vmStateSortRank(mb.value(QStringLiteral("state")).toString());
            if (ra != rb) return ra < rb;
            return ma.value(QStringLiteral("name")).toString() < mb.value(QStringLiteral("name")).toString();
        });

        applyVmList(list);
    });
}

void OmamoxController::applyVmList(const QVariantList& list) {
    const QVariantMap prevSelected = selectedVm();
    const bool listChanged = (list != m_vms);
    if (listChanged) {
        m_vms = list;
        emit vmsChanged();
    }

    if (!m_startupVmName.isEmpty() && !findVmByName(m_startupVmName).isEmpty()) {
        const QString target = m_startupVmName;
        m_startupVmName.clear();
        emit startupOptionsChanged();
        selectVm(target);
        return;
    }

    if (!listChanged) {
        return;
    }

    bool selChanged = false;
    if (!m_selectedVmName.isEmpty() && findVmByName(m_selectedVmName).isEmpty()) {
        m_selectedVmName.clear();
        if (!m_snapshots.isEmpty()) {
            m_snapshots.clear();
            emit snapshotsChanged();
        }
        selChanged = true;
    } else if (selectedVm() != prevSelected) {
        selChanged = true;
    }
    if (selChanged) {
        emit selectedVmChanged();
    }
}

void OmamoxController::setLocalDaemonAutoStartCommand(const QString& program, const QStringList& args) {
    m_daemonStartProgram = program;
    m_daemonStartArgs = args;
}

void OmamoxController::tryAutoStartLocalDaemon(quint64 gen) {
    m_localDaemonStartAttempted = true;
    m_localDaemonStartInFlight = true;

    auto* proc = new QProcess(this);
    auto handled = std::make_shared<bool>(false);
    auto finish = [this, proc, gen, handled](bool ok) {
        if (*handled) return;
        *handled = true;
        m_localDaemonStartInFlight = false;
        proc->deleteLater();
        if (gen != m_generation || !m_hostStore.activeHost().isLocal) {
            return;
        }
        if (ok) {
            QTimer::singleShot(300, this, [this, gen]() {
                if (gen == m_generation && m_hostStore.activeHost().isLocal) {
                    refreshAll();
                }
            });
        } else {
            refreshAll();
        }
    };

    connect(proc, &QProcess::finished, this, [finish](int exitCode, QProcess::ExitStatus exitStatus) {
        finish(exitStatus == QProcess::NormalExit && exitCode == 0);
    });
    connect(proc, &QProcess::errorOccurred, this, [finish](QProcess::ProcessError) {
        finish(false);
    });
    proc->start(m_daemonStartProgram, m_daemonStartArgs);
}

void OmamoxController::setStartupOptions(bool openNew, const QString& vmName, const QString& tab) {
    const QString cleanVm = vmName.trimmed();
    QString cleanTab = tab.trimmed().toLower();
    if (cleanTab != QLatin1String("terminal") && cleanTab != QLatin1String("screen")) {
        cleanTab.clear();
    }
    m_startupOpenNew = openNew;
    m_startupVmName = cleanVm;
    m_startupTab = cleanTab;
    emit startupOptionsChanged();

    if (!m_startupVmName.isEmpty() && !findVmByName(m_startupVmName).isEmpty()) {
        const QString target = m_startupVmName;
        m_startupVmName.clear();
        emit startupOptionsChanged();
        selectVm(target);
    }
}

void OmamoxController::consumeStartupOpenNew() {
    if (!m_startupOpenNew) return;
    m_startupOpenNew = false;
    emit startupOptionsChanged();
}

void OmamoxController::consumeStartupTab() {
    if (m_startupTab.isEmpty()) return;
    m_startupTab.clear();
    emit startupOptionsChanged();
}

void OmamoxController::seedPreviewState(const QVariantMap& hostInfo, const QVariantList& vms, const QString& selectedVmName) {
    m_connected = true;
    m_connectionError.clear();
    m_hostInfo = hostInfo;
    emit connectionChanged();
    emit hostInfoChanged();
    applyVmList(vms);
    if (!selectedVmName.isEmpty() && !findVmByName(selectedVmName).isEmpty()) {
        m_selectedVmName = selectedVmName;
        emit selectedVmChanged();
    }
}

void OmamoxController::fetchImages(quint64 gen) {
    m_api.get(QStringLiteral("/api/v1/images"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok() || !resp.json.isArray()) return;

        QVariantList list;
        for (const QJsonValue& v : resp.json.array()) {
            if (v.isObject()) {
                list.append(v.toObject().toVariantMap());
            }
        }
        if (list != m_images) {
            m_images = list;
            emit imagesChanged();
        }
    });
}

void OmamoxController::fetchPulls(quint64 gen) {
    m_api.get(QStringLiteral("/api/v1/images/pulls"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok() || !resp.json.isArray()) return;

        const bool wasActive = m_pullActive;
        const QString trackedId = m_pullJobId;

        QJsonObject activeJob;
        QJsonObject trackedJob;
        for (const QJsonValue& v : resp.json.array()) {
            if (!v.isObject()) continue;
            const QJsonObject obj = v.toObject();
            const QString id = obj.value(QStringLiteral("id")).toString();
            const QString status = obj.value(QStringLiteral("status")).toString();
            if (!trackedId.isEmpty() && id == trackedId) {
                trackedJob = obj;
            }
            if (activeJob.isEmpty() && status == QLatin1String("running")) {
                activeJob = obj;
            }
        }

        if (!activeJob.isEmpty()) {
            m_pullActive = true;
            m_pullJobId = activeJob.value(QStringLiteral("id")).toString();
            m_pullName = activeJob.value(QStringLiteral("name")).toString();
            m_pullPercent = activeJob.value(QStringLiteral("percent")).toDouble();
            m_pullBytesDone = activeJob.value(QStringLiteral("bytes_done")).toDouble();
            m_pullBytesTotal = activeJob.value(QStringLiteral("bytes_total")).toDouble();
            m_pullError.clear();
            emit pullChanged();
            return;
        }

        if (wasActive || !trackedJob.isEmpty()) {
            m_pullActive = false;
            m_pullJobId.clear();
            const QString status = trackedJob.value(QStringLiteral("status")).toString();
            const QString name = trackedJob.value(QStringLiteral("name")).toString();
            const QString err = trackedJob.value(QStringLiteral("error")).toString();
            if (status == QLatin1String("error") && !err.isEmpty()) {
                m_pullError = err;
                showToast(QStringLiteral("Image pull failed: %1").arg(err), true);
            } else if (status == QLatin1String("done") || (wasActive && status.isEmpty())) {
                m_pullPercent = 100.0;
                m_pullError.clear();
                showToast(QStringLiteral("Pulled %1").arg(name.isEmpty() ? QStringLiteral("base image") : name));
                fetchImages(gen);
                fetchImageUpdate(gen, false);
            }
            emit pullChanged();
        }
    });
}

void OmamoxController::startImagePullRequest(const QString& endpoint,
                                             const QJsonObject& body,
                                             const QString& initialName,
                                             const QString& errorPrefix) {
    m_pullActive = true;
    m_pullName = initialName;
    m_pullPercent = 0.0;
    m_pullBytesDone = 0.0;
    m_pullBytesTotal = 0.0;
    m_pullError.clear();
    emit pullChanged();

    const quint64 gen = m_generation;
    m_api.postJson(endpoint, body, [this, gen, errorPrefix](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok()) {
            m_pullActive = false;
            m_pullError = resp.error;
            emit pullChanged();
            showToast(QStringLiteral("%1: %2").arg(errorPrefix, resp.error), true);
            return;
        }
        const QJsonObject obj = resp.json.object();
        m_pullJobId = obj.value(QStringLiteral("id")).toString();
        const QString name = obj.value(QStringLiteral("name")).toString();
        if (!name.isEmpty()) {
            m_pullName = name;
        }
        emit pullChanged();
        fetchPulls(gen);
    }, 30000);
}

void OmamoxController::pullImage(const QString& url) {
    const QString target = url.trimmed().isEmpty() ? QStringLiteral("omarchy-cloud") : url.trimmed();
    QJsonObject body;
    body.insert(QStringLiteral("url"), target);
    startImagePullRequest(QStringLiteral("/api/v1/images/pull"),
                          body,
                          target,
                          QStringLiteral("Pull %1 failed").arg(target));
}

void OmamoxController::fetchImageUpdate(quint64 gen, bool refresh) {
    const QString path = refresh ? QStringLiteral("/api/v1/images/updates?refresh=1")
                                 : QStringLiteral("/api/v1/images/updates");
    m_api.get(path, [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok() || !resp.json.isObject()) {
            if (resp.status == 404 && !m_imageUpdate.isEmpty()) {
                m_imageUpdate.clear();
                emit imageUpdateChanged();
            }
            return;
        }
        const QVariantMap next = resp.json.object().toVariantMap();
        if (next != m_imageUpdate) {
            const QString prevChannel = m_imageUpdate.value(QStringLiteral("channel")).toString();
            m_imageUpdate = next;
            emit imageUpdateChanged();
            if (prevChannel != m_imageUpdate.value(QStringLiteral("channel")).toString()) {
                emit imagesChanged();
            }
        }
    });
}

void OmamoxController::checkImageUpdate(bool refresh) {
    fetchImageUpdate(m_generation, refresh);
}

void OmamoxController::pullImageUpdate() {
    const QString target = m_imageUpdate.value(QStringLiteral("latest_name")).toString();
    startImagePullRequest(QStringLiteral("/api/v1/images/update"),
                          {},
                          target.isEmpty() ? QStringLiteral("omarchy-cloud") : target,
                          QStringLiteral("Image update failed"));
}

void OmamoxController::fetchPresets(quint64 gen) {
    m_api.get(QStringLiteral("/api/v1/presets"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok() || !resp.json.isArray()) return;

        QVariantList list;
        for (const QJsonValue& v : resp.json.array()) {
            if (v.isObject()) {
                list.append(v.toObject().toVariantMap());
            }
        }
        if (!list.isEmpty() && list != m_presets) {
            m_presets = list;
            emit presetsChanged();
        }
    });
}

void OmamoxController::fetchRecipes(quint64 gen) {
    m_api.get(QStringLiteral("/api/v1/recipes"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok() || !resp.json.isArray()) {
            if (resp.status == 404 && !m_recipes.isEmpty()) {
                m_recipes.clear();
                emit recipesChanged();
            }
            return;
        }
        QVariantList list;
        for (const QJsonValue& v : resp.json.array()) {
            if (v.isObject()) {
                list.append(v.toObject().toVariantMap());
            }
        }
        if (list != m_recipes) {
            m_recipes = list;
            emit recipesChanged();
        }
    });
}

void OmamoxController::fetchPool(quint64 gen) {
    m_api.get(QStringLiteral("/api/v1/pool"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok() || !resp.json.isObject()) return;
        const QVariantMap pool = resp.json.object().toVariantMap();
        if (pool != m_pool) {
            m_pool = pool;
            emit poolChanged();
        }
    });
}

void OmamoxController::fetchDefaults(quint64 gen) {
    m_api.get(QStringLiteral("/api/v1/defaults"), [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (resp.status == 404) {
            const QVariantMap fallback = defaultHostDefaults();
            if (m_defaultsSupported || m_defaults != fallback) {
                m_defaultsSupported = false;
                m_defaults = fallback;
                emit defaultsChanged();
            }
            return;
        }
        if (!resp.ok() || !resp.json.isObject()) return;
        const QVariantMap next = resp.json.object().toVariantMap();
        if (!m_defaultsSupported || m_defaults != next) {
            m_defaultsSupported = true;
            m_defaults = next;
            emit defaultsChanged();
        }
    });
}

QVariantMap OmamoxController::findVmByName(const QString& name) const {
    for (const QVariant& item : m_vms) {
        const QVariantMap vm = item.toMap();
        if (vm.value(QStringLiteral("name")).toString() == name) {
            return vm;
        }
    }
    return {};
}

QVariantMap OmamoxController::selectedVm() const {
    return m_selectedVmName.isEmpty() ? QVariantMap{} : findVmByName(m_selectedVmName);
}

namespace {

QString cloudTrackForImage(const QVariantMap& img) {
    const QString name = img.value(QStringLiteral("name")).toString().trimmed().toLower();
    if (!name.startsWith(QLatin1String("omarchy-cloud"))) return {};
    const QString desc = img.value(QStringLiteral("description")).toString().trimmed().toLower();
    if (desc.startsWith(QLatin1String("omarchy rc "))) return QStringLiteral("rc");
    if (desc.startsWith(QLatin1String("omarchy stable "))) return QStringLiteral("stable");
    if (desc.startsWith(QLatin1String("omarchy edge "))) return QStringLiteral("edge");
    const QString prefix = QStringLiteral("omarchy-cloud-");
    if (!name.startsWith(prefix)) return QStringLiteral("edge");
    const QString ver = name.mid(prefix.size());
    if (ver == QLatin1String("rc") || ver.endsWith(QLatin1String("-rc")) || ver.contains(QLatin1String("rc"))) {
        return QStringLiteral("rc");
    }
    if (ver == QLatin1String("edge") || ver.endsWith(QLatin1String("-edge"))) return QStringLiteral("edge");
    if (ver.size() >= 10 && ver.at(4) == QLatin1Char('.') && ver.at(7) == QLatin1Char('.')) return QStringLiteral("edge");
    if (!ver.isEmpty() && ver.at(0).isDigit()) return QStringLiteral("stable");
    return QStringLiteral("edge");
}

} // namespace

QVariantList OmamoxController::baseTemplates() const {
    QVariantList out;
    const QString activeTrack = m_imageUpdate.value(QStringLiteral("channel")).toString().trimmed().toLower();
    for (const QVariant& item : m_images) {
        QVariantMap img = item.toMap();
        if (img.value(QStringLiteral("kind")).toString() != QLatin1String("iso")) {
            img.insert(QStringLiteral("cloud_track"), cloudTrackForImage(img));
            out.append(img);
        }
    }
    const auto rankOf = [&](const QVariantMap& img) {
        const QString track = img.value(QStringLiteral("cloud_track")).toString();
        if (!activeTrack.isEmpty() && track == activeTrack) return 0;
        if (track == QLatin1String("stable")) return 1;
        if (track == QLatin1String("rc")) return 2;
        if (track == QLatin1String("edge")) return 3;
        return 4;
    };
    std::stable_sort(out.begin(), out.end(), [&](const QVariant& a, const QVariant& b) {
        const QVariantMap ma = a.toMap();
        const QVariantMap mb = b.toMap();
        const int ra = rankOf(ma);
        const int rb = rankOf(mb);
        if (ra != rb) return ra < rb;
        const QString ca = ma.value(QStringLiteral("created_at")).toString();
        const QString cb = mb.value(QStringLiteral("created_at")).toString();
        if (ca != cb) return ca > cb;
        return ma.value(QStringLiteral("name")).toString() > mb.value(QStringLiteral("name")).toString();
    });
    return out;
}

QVariantList OmamoxController::installerIsos() const {
    QVariantList out;
    for (const QVariant& item : m_images) {
        const QVariantMap img = item.toMap();
        if (img.value(QStringLiteral("kind")).toString() == QLatin1String("iso")) {
            out.append(img);
        }
    }
    return out;
}

void OmamoxController::selectVm(const QString& name) {
    if (m_selectedVmName == name) {
        return;
    }
    m_selectedVmName = name;
    m_snapshots.clear();
    m_recording = false;
    m_recordingPath.clear();
    emit selectedVmChanged();
    emit snapshotsChanged();
    emit recordingChanged();

    if (!name.isEmpty()) {
        refreshSnapshots(name);
        refreshRecordStatus(name);
    }
}

void OmamoxController::createVm(const QVariantMap& params) {
    QJsonObject payload;
    const QString name = params.value(QStringLiteral("name")).toString().trimmed();
    if (!name.isEmpty()) {
        payload.insert(QStringLiteral("name"), name);
    }

    const QString sourceKind = params.value(QStringLiteral("sourceKind")).toString();
    const QString image = params.value(QStringLiteral("image")).toString().trimmed();
    const QString iso = params.value(QStringLiteral("iso")).toString().trimmed();
    if (sourceKind == QLatin1String("iso") || (!iso.isEmpty() && image.isEmpty())) {
        if (!iso.isEmpty()) {
            payload.insert(QStringLiteral("iso"), iso);
        }
    } else if (!image.isEmpty()) {
        payload.insert(QStringLiteral("image"), image);
    }

    const QString mode = params.value(QStringLiteral("mode"), QStringLiteral("tiny")).toString();
    payload.insert(QStringLiteral("mode"), mode);
    payload.insert(QStringLiteral("tiny_mode"), mode == QLatin1String("tiny"));
    const QString preset = params.value(QStringLiteral("preset")).toString().trimmed();
    if (!preset.isEmpty()) {
        payload.insert(QStringLiteral("preset"), preset);
    }
    if (params.contains(QStringLiteral("headless"))) {
        payload.insert(QStringLiteral("headless"), params.value(QStringLiteral("headless")).toBool());
    }

    if (params.contains(QStringLiteral("uefi"))) {
        payload.insert(QStringLiteral("uefi"), params.value(QStringLiteral("uefi")).toBool());
    }
    const QString username = params.value(QStringLiteral("username")).toString().trimmed();
    if (!username.isEmpty()) {
        payload.insert(QStringLiteral("username"), username);
    }
    const QString password = params.value(QStringLiteral("password")).toString();
    if (!password.isEmpty()) {
        payload.insert(QStringLiteral("password"), password);
    }
    payload.insert(QStringLiteral("ephemeral"), params.value(QStringLiteral("ephemeral"), false).toBool());
    payload.insert(QStringLiteral("start_now"), params.value(QStringLiteral("startNow"), true).toBool());

    if (params.contains(QStringLiteral("isolateNetwork"))) {
        payload.insert(QStringLiteral("isolate_network"), params.value(QStringLiteral("isolateNetwork")).toBool());
    }
    if (params.contains(QStringLiteral("pureTailscaleSsh"))) {
        payload.insert(QStringLiteral("pure_tailscale_ssh"), params.value(QStringLiteral("pureTailscaleSsh")).toBool());
    }
    if (params.contains(QStringLiteral("tailscaleAcceptRoutes"))) {
        payload.insert(QStringLiteral("tailscale_accept_routes"), params.value(QStringLiteral("tailscaleAcceptRoutes")).toBool());
    }
    const QString tsKey = params.value(QStringLiteral("tailscaleAuthKey")).toString().trimmed();
    if (!tsKey.isEmpty()) {
        payload.insert(QStringLiteral("tailscale"), true);
        payload.insert(QStringLiteral("tailscale_auth_key"), tsKey);
    }
    const QString cloudInit = params.value(QStringLiteral("cloudInit")).toString();
    if (!cloudInit.trimmed().isEmpty()) {
        payload.insert(QStringLiteral("cloud_init"), cloudInit);
    }
    const QVariantList ports = params.value(QStringLiteral("portForwards")).toList();
    if (!ports.isEmpty()) {
        QJsonArray arr;
        for (const QVariant& item : ports) {
            arr.append(QJsonObject::fromVariantMap(item.toMap()));
        }
        payload.insert(QStringLiteral("port_forwards"), arr);
    }

    const QString busyLabel = QStringLiteral("Creating VM…");
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    m_api.postJson(QStringLiteral("/api/v1/vms"), payload, [this, gen, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Create VM failed: %1").arg(resp.error), true);
            return;
        }
        const QString createdName = resp.json.object().value(QStringLiteral("name")).toString();
        showToast(QStringLiteral("Created %1").arg(createdName));
        fetchVms(gen);
        if (!createdName.isEmpty()) {
            selectVm(createdName);
            emit vmCreated(createdName);
        }
    }, 60000);
}

void OmamoxController::postVmAction(const QString& name,
                                    const QString& action,
                                    const QString& busyLabel,
                                    const QString& doneVerb,
                                    const QJsonObject& body,
                                    int timeoutMs) {
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    const QString path = QStringLiteral("/api/v1/vms/%1/%2").arg(urlEncodeSegment(name), action);
    m_api.postJson(path, body, [this, gen, name, busyLabel, doneVerb](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("%1 failed: %2").arg(doneVerb, resp.error), true);
            return;
        }
        showToast(QStringLiteral("%1 %2").arg(doneVerb, name));
        fetchVms(gen);
    }, timeoutMs);
}

void OmamoxController::startVm(const QString& name) {
    postVmAction(name, QStringLiteral("start"), QStringLiteral("Starting %1…").arg(name), QStringLiteral("Started"));
}

void OmamoxController::stopVm(const QString& name, bool force) {
    QJsonObject body;
    if (force) body.insert(QStringLiteral("force"), true);
    postVmAction(name,
                 QStringLiteral("stop"),
                 force ? QStringLiteral("Force stopping %1…").arg(name) : QStringLiteral("Stopping %1…").arg(name),
                 QStringLiteral("Stopped"),
                 body);
}

void OmamoxController::restartVm(const QString& name) {
    postVmAction(name, QStringLiteral("restart"), QStringLiteral("Restarting %1…").arg(name), QStringLiteral("Restarted"));
}

void OmamoxController::pauseVm(const QString& name) {
    postVmAction(name, QStringLiteral("pause"), QStringLiteral("Pausing %1…").arg(name), QStringLiteral("Paused"), {}, 15000);
}

void OmamoxController::resumeVm(const QString& name) {
    postVmAction(name, QStringLiteral("resume"), QStringLiteral("Resuming %1…").arg(name), QStringLiteral("Resumed"), {}, 15000);
}

void OmamoxController::deleteVm(const QString& name, bool force) {
    const QString busyLabel = QStringLiteral("Deleting %1…").arg(name);
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    const QString path = QStringLiteral("/api/v1/vms/%1%2")
        .arg(urlEncodeSegment(name), force ? QStringLiteral("?force=true") : QString());
    m_api.del(path, [this, gen, name, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Delete failed: %1").arg(resp.error), true);
            return;
        }
        if (m_selectedVmName == name) {
            selectVm(QString());
        }
        emit vmDeleted(name);
        showToast(QStringLiteral("Deleted %1").arg(name));
        fetchVms(gen);
    }, 30000);
}

void OmamoxController::sealVm(const QString& name, const QString& imageName, const QString& description) {
    if (imageName.trimmed().isEmpty()) {
        showToast(QStringLiteral("Template name is required"), true);
        return;
    }
    const QString busyLabel = QStringLiteral("Saving %1 as template…").arg(name);
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    QJsonObject body;
    body.insert(QStringLiteral("image_name"), imageName.trimmed());
    if (!description.trimmed().isEmpty()) {
        body.insert(QStringLiteral("description"), description.trimmed());
    }
    body.insert(QStringLiteral("tiny_ready"), true);

    m_api.postJson(QStringLiteral("/api/v1/vms/%1/seal").arg(urlEncodeSegment(name)), body, [this, gen, imageName, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Save as template failed: %1").arg(resp.error), true);
            return;
        }
        showToast(QStringLiteral("Saved template %1").arg(imageName.trimmed()));
        fetchImages(gen);
        fetchVms(gen);
    }, 180000);
}

void OmamoxController::launchControl(const QString& name, bool headless) {
    const HostConfig host = m_hostStore.activeHost();
    const QVariantMap vm = findVmByName(name);

    if (!host.isLocal) {
        const VmSshTarget target = vmSshTarget(vm);
        if (target.tailscaleHost.isEmpty()) {
            showToast(host.isRemoteSsh()
                ? QStringLiteral("Use the Screen tab or run: ssh -t %1 omamox control %2").arg(host.sshHost, name)
                : QStringLiteral("Remote VM %1 has no Tailscale address yet").arg(name), true);
            return;
        }
        QStringList args;
        if (headless) {
            args << QStringLiteral("--headless");
        }
        args << QStringLiteral("%1@%2").arg(target.user, target.tailscaleHost);
        if (QProcess::startDetached(QStringLiteral("gliff"), args)) {
            showToast(QStringLiteral("Launching Control for %1").arg(name));
        } else {
            showToast(QStringLiteral("Could not launch gliff — is gliff installed?"), true);
        }
        return;
    }

    QJsonObject body;
    body.insert(QStringLiteral("headless"), headless);
    const quint64 gen = m_generation;
    m_api.postJson(QStringLiteral("/api/v1/vms/%1/gliff").arg(urlEncodeSegment(name)), body, [this, gen, name](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok()) {
            showToast(QStringLiteral("Control launch failed: %1").arg(resp.error), true);
            return;
        }
        const QJsonObject obj = resp.json.object();
        if (!obj.value(QStringLiteral("gliff_available")).toBool(true)) {
            const QString cmd = obj.value(QStringLiteral("command")).toString();
            showToast(cmd.isEmpty() ? QStringLiteral("gliff is not installed on this host")
                                    : QStringLiteral("gliff not found. Run: %1").arg(cmd), true);
            return;
        }
        showToast(QStringLiteral("Control opened for %1").arg(name));
    });
}

void OmamoxController::refreshRecordStatus(const QString& name) {
    const quint64 gen = m_generation;
    m_api.get(QStringLiteral("/api/v1/vms/%1/record").arg(urlEncodeSegment(name)), [this, gen, name](const ApiResponse& resp) {
        if (gen != m_generation || m_selectedVmName != name) return;
        if (!resp.ok() || !resp.json.isObject()) {
            if (m_recording) {
                m_recording = false;
                m_recordingPath.clear();
                emit recordingChanged();
            }
            return;
        }
        const QJsonObject obj = resp.json.object();
        const bool rec = obj.value(QStringLiteral("recording")).toBool(obj.value(QStringLiteral("active")).toBool(false));
        const QString path = obj.value(QStringLiteral("path")).toString(obj.value(QStringLiteral("output")).toString());
        if (rec != m_recording || path != m_recordingPath) {
            m_recording = rec;
            m_recordingPath = path;
            emit recordingChanged();
        }
    });
}

void OmamoxController::toggleRecording(const QString& name) {
    const quint64 gen = m_generation;
    const bool stopping = m_recording;
    const QString endpoint = stopping
        ? QStringLiteral("/api/v1/vms/%1/record/stop").arg(urlEncodeSegment(name))
        : QStringLiteral("/api/v1/vms/%1/record/start").arg(urlEncodeSegment(name));

    const QString busyLabel = stopping ? QStringLiteral("Stopping recording…") : QStringLiteral("Starting recording…");
    beginBusy(busyLabel);
    m_api.postJson(endpoint, {}, [this, gen, name, stopping, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Recording failed: %1").arg(resp.error), true);
            return;
        }
        const QJsonObject obj = resp.json.object();
        m_recording = !stopping;
        m_recordingPath = obj.value(QStringLiteral("path")).toString(obj.value(QStringLiteral("output")).toString());
        emit recordingChanged();
        if (stopping) {
            showToast(m_recordingPath.isEmpty()
                ? QStringLiteral("Recording saved")
                : QStringLiteral("Saved recording: %1").arg(m_recordingPath));
        } else {
            showToast(QStringLiteral("Recording %1…").arg(name));
        }
    }, 30000);
}

void OmamoxController::takeScreenshot(const QString& name) {
    const QString busyLabel = QStringLiteral("Capturing screenshot…");
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    m_api.get(QStringLiteral("/api/v1/vms/%1/screenshot").arg(urlEncodeSegment(name)), [this, gen, name, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok() || resp.raw.isEmpty()) {
            showToast(QStringLiteral("Screenshot failed: %1").arg(resp.error.isEmpty() ? QStringLiteral("empty image") : resp.error), true);
            return;
        }
        QString ext = QStringLiteral("png");
        if (resp.contentType.contains(QStringLiteral("ppm"), Qt::CaseInsensitive) || resp.raw.startsWith("P6")) {
            ext = QStringLiteral("ppm");
        } else if (resp.contentType.contains(QStringLiteral("jpeg"), Qt::CaseInsensitive)) {
            ext = QStringLiteral("jpg");
        }
        QString dir = QStandardPaths::writableLocation(QStandardPaths::PicturesLocation);
        if (dir.isEmpty() || !QDir(dir).exists()) {
            dir = QDir::tempPath();
        }
        const QString ts = QDateTime::currentDateTime().toString(QStringLiteral("yyyyMMdd-HHmmss"));
        const QString filePath = QDir(dir).filePath(QStringLiteral("omamox-%1-%2.%3").arg(name, ts, ext));
        QFile f(filePath);
        if (!f.open(QIODevice::WriteOnly | QIODevice::Truncate)) {
            showToast(QStringLiteral("Failed to write %1").arg(filePath), true);
            return;
        }
        f.write(resp.raw);
        f.close();
        showToast(QStringLiteral("Screenshot saved to %1").arg(filePath));
    }, 20000);
}

void OmamoxController::refreshSnapshots(const QString& vmName) {
    const quint64 gen = m_generation;
    m_api.get(QStringLiteral("/api/v1/vms/%1/snapshots").arg(urlEncodeSegment(vmName)), [this, gen, vmName](const ApiResponse& resp) {
        if (gen != m_generation || m_selectedVmName != vmName) return;
        if (!resp.ok() || !resp.json.isArray()) return;
        QVariantList list;
        for (const QJsonValue& v : resp.json.array()) {
            if (v.isObject()) list.append(v.toObject().toVariantMap());
        }
        if (list != m_snapshots) {
            m_snapshots = list;
            emit snapshotsChanged();
        }
    });
}

void OmamoxController::createSnapshot(const QString& vmName, const QString& snapName, bool diskOnly, int keep) {
    const QString busyLabel = diskOnly ? QStringLiteral("Creating disk snapshot…") : QStringLiteral("Creating snapshot…");
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    QJsonObject body;
    if (!snapName.trimmed().isEmpty()) {
        body.insert(QStringLiteral("name"), snapName.trimmed());
    }
    if (diskOnly) {
        body.insert(QStringLiteral("disk_only"), true);
    }
    if (keep > 0) {
        body.insert(QStringLiteral("keep"), keep);
    }
    m_api.postJson(QStringLiteral("/api/v1/vms/%1/snapshots").arg(urlEncodeSegment(vmName)), body, [this, gen, vmName, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Snapshot failed: %1").arg(resp.error), true);
            return;
        }
        const QString created = resp.json.object().value(QStringLiteral("name")).toString();
        showToast(QStringLiteral("Created snapshot %1").arg(created));
        refreshSnapshots(vmName);
    }, 60000);
}

void OmamoxController::pruneSnapshots(const QString& vmName, int keep) {
    if (keep < 1) {
        showToast(QStringLiteral("Keep count must be at least 1"), true);
        return;
    }
    const QString busyLabel = QStringLiteral("Pruning snapshots…");
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    QJsonObject body;
    body.insert(QStringLiteral("keep"), keep);
    m_api.postJson(QStringLiteral("/api/v1/vms/%1/snapshots/prune").arg(urlEncodeSegment(vmName)), body, [this, gen, vmName, keep, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Prune snapshots failed: %1").arg(resp.error), true);
            return;
        }
        const int deleted = resp.json.object().value(QStringLiteral("deleted")).toArray().size();
        showToast(deleted > 0
                      ? QStringLiteral("Pruned %1 snapshot(s), keeping %2").arg(deleted).arg(keep)
                      : QStringLiteral("No snapshots to prune (keeping %1)").arg(keep));
        refreshSnapshots(vmName);
    }, 60000);
}

void OmamoxController::restoreSnapshot(const QString& vmName, const QString& snapName) {
    const QString busyLabel = QStringLiteral("Restoring %1…").arg(snapName);
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    m_api.postJson(QStringLiteral("/api/v1/vms/%1/snapshots/%2/restore").arg(urlEncodeSegment(vmName), urlEncodeSegment(snapName)),
                   {}, [this, gen, vmName, snapName, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Restore failed: %1").arg(resp.error), true);
            return;
        }
        showToast(QStringLiteral("Restored %1").arg(snapName));
        fetchVms(gen);
        refreshSnapshots(vmName);
    }, 60000);
}

void OmamoxController::deleteSnapshot(const QString& vmName, const QString& snapName) {
    const QString busyLabel = QStringLiteral("Deleting snapshot…");
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    m_api.del(QStringLiteral("/api/v1/vms/%1/snapshots/%2").arg(urlEncodeSegment(vmName), urlEncodeSegment(snapName)),
              [this, gen, vmName, snapName, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Delete snapshot failed: %1").arg(resp.error), true);
            return;
        }
        showToast(QStringLiteral("Deleted snapshot %1").arg(snapName));
        refreshSnapshots(vmName);
    });
}

void OmamoxController::deleteImage(const QString& name) {
    const QString busyLabel = QStringLiteral("Deleting template %1…").arg(name);
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    m_api.del(QStringLiteral("/api/v1/images/%1").arg(urlEncodeSegment(name)), [this, gen, name, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Delete template failed: %1").arg(resp.error), true);
            return;
        }
        showToast(QStringLiteral("Deleted template %1").arg(name));
        fetchImages(gen);
        fetchImageUpdate(gen, false);
    });
}

void OmamoxController::saveDefaults(const QVariantMap& newDefaults) {
    QJsonObject body;
    body.insert(QStringLiteral("isolate_network"), newDefaults.value(QStringLiteral("isolate_network")).toBool());
    body.insert(QStringLiteral("pure_tailscale_ssh"), newDefaults.value(QStringLiteral("pure_tailscale_ssh")).toBool());
    body.insert(QStringLiteral("tailscale_accept_routes"), newDefaults.value(QStringLiteral("tailscale_accept_routes"), true).toBool());
    body.insert(QStringLiteral("default_cloud_init"), newDefaults.value(QStringLiteral("default_cloud_init")).toString());
    if (newDefaults.contains(QStringLiteral("headless"))) {
        body.insert(QStringLiteral("headless"), newDefaults.value(QStringLiteral("headless")).toBool());
    }
    if (newDefaults.contains(QStringLiteral("default_auto_start"))) {
        body.insert(QStringLiteral("default_auto_start"), newDefaults.value(QStringLiteral("default_auto_start")).toBool());
    }
    if (newDefaults.contains(QStringLiteral("cloud_channel"))) {
        body.insert(QStringLiteral("cloud_channel"), newDefaults.value(QStringLiteral("cloud_channel")).toString());
    }
    for (const QString& key : {
             QStringLiteral("default_vcpus"),
             QStringLiteral("default_memory_mb"),
             QStringLiteral("default_disk_gb"),
             QStringLiteral("host_mem_reserve_mb"),
             QStringLiteral("host_disk_reserve_gb"),
             QStringLiteral("max_vms"),
             QStringLiteral("snapshot_keep"),
         }) {
        if (newDefaults.contains(key)) {
            body.insert(key, newDefaults.value(key).toInt());
        }
    }

    const QString busyLabel = QStringLiteral("Saving hypervisor defaults…");
    beginBusy(busyLabel);
    const quint64 gen = m_generation;
    m_api.putJson(QStringLiteral("/api/v1/defaults"), body, [this, gen, busyLabel](const ApiResponse& resp) {
        if (gen != m_generation) return;
        endBusy(busyLabel);
        if (!resp.ok()) {
            showToast(QStringLiteral("Save defaults failed: %1").arg(resp.error), true);
            return;
        }
        m_defaults = resp.json.object().toVariantMap();
        m_defaultsSupported = true;
        emit defaultsChanged();
        emit imagesChanged();
        fetchImageUpdate(gen, true);
        fetchImages(gen);
        fetchPool(gen);
        showToast(QStringLiteral("Saved hypervisor defaults"));
    });
}

void OmamoxController::setPoolTarget(int target, const QString& image) {
    QJsonObject body;
    body.insert(QStringLiteral("target"), target);
    if (!image.trimmed().isEmpty()) {
        body.insert(QStringLiteral("image"), image.trimmed());
    }
    const quint64 gen = m_generation;
    m_api.putJson(QStringLiteral("/api/v1/pool"), body, [this, gen](const ApiResponse& resp) {
        if (gen != m_generation) return;
        if (!resp.ok()) {
            showToast(QStringLiteral("Standby pool update failed: %1").arg(resp.error), true);
            return;
        }
        m_pool = resp.json.object().toVariantMap();
        emit poolChanged();
        showToast(QStringLiteral("Updated warm standby pool"));
    });
}

void OmamoxController::copyToClipboard(const QString& text) {
    if (auto* cb = QGuiApplication::clipboard()) {
        cb->setText(text);
        showToast(QStringLiteral("Copied to clipboard"));
    }
}

void OmamoxController::clearToast() {
    if (!m_toastMessage.isEmpty()) {
        m_toastMessage.clear();
        m_toastIsError = false;
        emit toastChanged();
    }
}

void OmamoxController::showToast(const QString& msg, bool isError) {
    m_toastMessage = msg;
    m_toastIsError = isError;
    emit toastChanged();
    m_toastTimer.start();
}

void OmamoxController::setLoading(bool loading) {
    if (m_loading != loading) {
        m_loading = loading;
        emit loadingChanged();
    }
}

void OmamoxController::beginBusy(const QString& action) {
    m_busyActions.append(action);
    if (m_busyAction != action) {
        m_busyAction = action;
        emit busyActionChanged();
    }
}

void OmamoxController::endBusy(const QString& action) {
    const qsizetype idx = m_busyActions.lastIndexOf(action);
    if (idx >= 0) {
        m_busyActions.removeAt(idx);
    } else if (!m_busyActions.isEmpty()) {
        m_busyActions.removeLast();
    }
    const QString next = m_busyActions.isEmpty() ? QString() : m_busyActions.last();
    if (m_busyAction != next) {
        m_busyAction = next;
        emit busyActionChanged();
    }
}

void OmamoxController::clearBusy() {
    m_busyActions.clear();
    if (!m_busyAction.isEmpty()) {
        m_busyAction.clear();
        emit busyActionChanged();
    }
}

QString OmamoxController::localSshConfigPath() const {
    const QString dataDir = qEnvironmentVariable("OMAMOX_DATA_DIR").trimmed();
    const QString base = dataDir.isEmpty()
        ? QDir::home().filePath(QStringLiteral(".local/share/omamox"))
        : dataDir;
    return QDir(base).filePath(QStringLiteral("ssh_config"));
}

OmamoxController::VmSshTarget OmamoxController::vmSshTarget(const QVariantMap& vm) const {
    const HostConfig host = m_hostStore.activeHost();
    VmSshTarget t;
    t.user = vm.value(QStringLiteral("username"), QStringLiteral("omarchy")).toString();
    const QString tsDns = vm.value(QStringLiteral("tailscale_dns")).toString().trimmed();
    const QString tsIp = vm.value(QStringLiteral("tailscale_ip")).toString().trimmed();
    t.tailscaleHost = !tsDns.isEmpty() ? tsDns : tsIp;
    const bool pureTs = vm.value(QStringLiteral("pure_tailscale_ssh")).toBool();
    t.useTailscale = (!host.isLocal && !host.isRemoteSsh()) || pureTs;
    t.useTailscaleSsh = host.useTailscaleSsh || pureTs;
    return t;
}

QString OmamoxController::sshCommandForVm(const QVariantMap& vm) const {
    const HostConfig host = m_hostStore.activeHost();
    const VmSshTarget t = vmSshTarget(vm);
    const QString name = vm.value(QStringLiteral("name")).toString();
    if (host.isRemoteSsh()) {
        if (vm.value(QStringLiteral("pure_tailscale_ssh")).toBool() && !t.tailscaleHost.isEmpty()) {
            return QStringLiteral("tailscale ssh %1@%2").arg(t.user, t.tailscaleHost);
        }
        return QStringLiteral("ssh -t %1 omamox ssh %2").arg(host.sshHost, name);
    }
    if (t.useTailscale && !t.tailscaleHost.isEmpty()) {
        return t.useTailscaleSsh
            ? QStringLiteral("tailscale ssh %1@%2").arg(t.user, t.tailscaleHost)
            : QStringLiteral("ssh %1@%2").arg(t.user, t.tailscaleHost);
    }
    return QStringLiteral("omamox ssh %1").arg(name);
}

QString OmamoxController::gliffCommandForVm(const QVariantMap& vm) const {
    const HostConfig host = m_hostStore.activeHost();
    const QString name = vm.value(QStringLiteral("name")).toString();
    if (host.isRemoteSsh()) {
        return QStringLiteral("ssh -t %1 omamox control %2").arg(host.sshHost, name);
    }
    if (host.isLocal) {
        return QStringLiteral("omamox control %1").arg(name);
    }
    const VmSshTarget t = vmSshTarget(vm);
    if (!t.tailscaleHost.isEmpty()) {
        return QStringLiteral("gliff %1@%2").arg(t.user, t.tailscaleHost);
    }
    return QStringLiteral("omamox control %1").arg(name);
}

QVariantMap OmamoxController::terminalCommand(const QString& vmName, const QString& mode) const {
    QVariantMap out;
    const HostConfig host = m_hostStore.activeHost();
    if (host.isRemoteSsh()) {
        QStringList args{
            QStringLiteral("-tt"),
            QStringLiteral("-o"), QStringLiteral("ConnectTimeout=8"),
            QStringLiteral("-o"), QStringLiteral("ServerAliveInterval=15"),
            host.sshHost,
            QStringLiteral("omamox"),
            QStringLiteral("ssh"),
        };
        if (mode == QLatin1String("serial")) {
            args << QStringLiteral("--serial");
        }
        args << shellArg(vmName);
        out.insert(QStringLiteral("program"), QStringLiteral("ssh"));
        out.insert(QStringLiteral("args"), args);
        return out;
    }

    const QString siblingOmamox = QDir(QCoreApplication::applicationDirPath()).filePath(QStringLiteral("omamox"));
    const QString omamoxExe = QFileInfo(siblingOmamox).isExecutable() ? siblingOmamox : QStringLiteral("omamox");
    if (mode == QLatin1String("serial")) {
        QStringList args;
        if (!host.isLocal && !host.url.trimmed().isEmpty()) {
            args << QStringLiteral("--addr") << host.url.trimmed();
            if (!host.token.trimmed().isEmpty()) {
                args << QStringLiteral("--token") << host.token.trimmed();
            }
            args << QStringLiteral("console") << vmName;
        } else {
            args << QStringLiteral("ssh") << QStringLiteral("--serial") << vmName;
        }
        out.insert(QStringLiteral("program"), omamoxExe);
        out.insert(QStringLiteral("args"), args);
        return out;
    }

    const VmSshTarget t = vmSshTarget(findVmByName(vmName));
    if (t.useTailscale) {
        if (t.tailscaleHost.isEmpty()) {
            out.insert(QStringLiteral("error"), QStringLiteral("Waiting for Tailscale DNS/IP on %1").arg(vmName));
            return out;
        }
        if (t.useTailscaleSsh) {
            out.insert(QStringLiteral("program"), QStringLiteral("tailscale"));
            out.insert(QStringLiteral("args"), QStringList{QStringLiteral("ssh"), QStringLiteral("%1@%2").arg(t.user, t.tailscaleHost)});
            return out;
        }
        out.insert(QStringLiteral("program"), QStringLiteral("ssh"));
        out.insert(QStringLiteral("args"), QStringList{
            QStringLiteral("-tt"),
            QStringLiteral("-o"), QStringLiteral("ConnectTimeout=8"),
            QStringLiteral("-o"), QStringLiteral("ServerAliveInterval=15"),
            QStringLiteral("-o"), QStringLiteral("StrictHostKeyChecking=accept-new"),
            QStringLiteral("%1@%2").arg(t.user, t.tailscaleHost),
        });
        return out;
    }

    out.insert(QStringLiteral("program"), omamoxExe);
    out.insert(QStringLiteral("args"), QStringList{QStringLiteral("ssh"), vmName});
    return out;
}

QVariantMap OmamoxController::desktopSpec(const QString& vmName) const {
    QVariantMap out;
    const QVariantMap vm = findVmByName(vmName);
    if (vm.isEmpty()) {
        out.insert(QStringLiteral("error"), QStringLiteral("VM not found"));
        return out;
    }

    const HostConfig host = m_hostStore.activeHost();
    const VmSshTarget t = vmSshTarget(vm);
    const QString osType = vm.value(QStringLiteral("os_type")).toString().toLower();
    const bool isWindows = osType == QLatin1String("windows") || vm.value(QStringLiteral("windows")).toBool();
    const bool isHeadless = vm.value(QStringLiteral("headless")).toBool();
    const bool isoOnly = !vm.value(QStringLiteral("iso")).toString().isEmpty() && vm.value(QStringLiteral("image")).toString().isEmpty();
    out.insert(QStringLiteral("preferVnc"), !isHeadless && (isWindows || isoOnly));
    out.insert(QStringLiteral("allowVncFallback"), !isHeadless && (isWindows || isoOnly));
    out.insert(QStringLiteral("headless"), isHeadless);

    // 1. Gliff over SSH (ssh -T ... gliff-server --stdio) when guest can run Hyprland
    //    Uses default --output auto to mirror the VM's existing screen (e.g. 1080p Virtual-1)
    //    without attaching a second monitor, falling back to headless only if no monitor exists.
    if (!isWindows) {
        if (host.isRemoteSsh()) {
            const QString remoteCmd = QStringLiteral(
                "ssh -T -o BatchMode=yes -o Compression=no -o IPQoS=lowdelay "
                "-o ControlMaster=no -o ControlPath=none -o ConnectTimeout=4 "
                "-F \"${HOME}/.local/share/omamox/ssh_config\" "
                "-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "
                "%1 'gliff-server --stdio'")
                .arg(shellArg(QStringLiteral("omamox-%1").arg(vmName)));
            out.insert(QStringLiteral("gliffProgram"), QStringLiteral("ssh"));
            out.insert(QStringLiteral("gliffArgs"), QStringList{
                QStringLiteral("-T"),
                QStringLiteral("-o"), QStringLiteral("BatchMode=yes"),
                QStringLiteral("-o"), QStringLiteral("Compression=no"),
                QStringLiteral("-o"), QStringLiteral("IPQoS=lowdelay"),
                QStringLiteral("-o"), QStringLiteral("ControlMaster=no"),
                QStringLiteral("-o"), QStringLiteral("ControlPath=none"),
                QStringLiteral("-o"), QStringLiteral("ConnectTimeout=6"),
                QStringLiteral("-o"), QStringLiteral("ServerAliveInterval=15"),
                host.sshHost,
                remoteCmd,
            });
        } else if (t.useTailscale) {
            if (!t.tailscaleHost.isEmpty()) {
                if (t.useTailscaleSsh) {
                    out.insert(QStringLiteral("gliffProgram"), QStringLiteral("tailscale"));
                    out.insert(QStringLiteral("gliffArgs"), QStringList{
                        QStringLiteral("ssh"),
                        QStringLiteral("%1@%2").arg(t.user, t.tailscaleHost),
                        QStringLiteral("gliff-server --stdio"),
                    });
                } else {
                    out.insert(QStringLiteral("gliffProgram"), QStringLiteral("ssh"));
                    out.insert(QStringLiteral("gliffArgs"), QStringList{
                        QStringLiteral("-T"),
                        QStringLiteral("-o"), QStringLiteral("BatchMode=yes"),
                        QStringLiteral("-o"), QStringLiteral("Compression=no"),
                        QStringLiteral("-o"), QStringLiteral("IPQoS=lowdelay"),
                        QStringLiteral("-o"), QStringLiteral("ControlMaster=no"),
                        QStringLiteral("-o"), QStringLiteral("ControlPath=none"),
                        QStringLiteral("-o"), QStringLiteral("ConnectTimeout=4"),
                        QStringLiteral("-o"), QStringLiteral("ServerAliveInterval=15"),
                        QStringLiteral("-o"), QStringLiteral("StrictHostKeyChecking=accept-new"),
                        QStringLiteral("%1@%2").arg(t.user, t.tailscaleHost),
                        QStringLiteral("gliff-server --stdio"),
                    });
                }
            }
        } else {
            QStringList args{
                QStringLiteral("-T"),
                QStringLiteral("-o"), QStringLiteral("BatchMode=yes"),
                QStringLiteral("-o"), QStringLiteral("Compression=no"),
                QStringLiteral("-o"), QStringLiteral("IPQoS=lowdelay"),
                QStringLiteral("-o"), QStringLiteral("ControlMaster=no"),
                QStringLiteral("-o"), QStringLiteral("ControlPath=none"),
            };
            const QString sshCfg = localSshConfigPath();
            if (QFileInfo::exists(sshCfg)) {
                args << QStringLiteral("-F") << sshCfg;
            }
            args << QStringLiteral("-o") << QStringLiteral("ConnectTimeout=4")
                 << QStringLiteral("-o") << QStringLiteral("ServerAliveInterval=15")
                 << QStringLiteral("-o") << QStringLiteral("StrictHostKeyChecking=no")
                 << QStringLiteral("-o") << QStringLiteral("UserKnownHostsFile=/dev/null")
                 << QStringLiteral("omamox-%1").arg(vmName)
                 << QStringLiteral("gliff-server --stdio");
            out.insert(QStringLiteral("gliffProgram"), QStringLiteral("ssh"));
            out.insert(QStringLiteral("gliffArgs"), args);
        }
    }

    // 2. QEMU VNC fallback: direct local Unix socket or remote daemon /ws/vnc WebSocket
    // Pure --headless VMs launch with -vga none -display none and expose no VNC socket.
    if (isHeadless) {
        if (out.value(QStringLiteral("gliffProgram")).toString().isEmpty()) {
            out.insert(QStringLiteral("error"), QStringLiteral("Headless VM (no virtual display — use Terminal or Serial)"));
        }
        return out;
    }
    if (host.isLocal) {
        const QString runtimeName = vm.value(QStringLiteral("runtime_name")).toString().trimmed().isEmpty()
            ? vmName
            : vm.value(QStringLiteral("runtime_name")).toString().trimmed();
        QString runRoot = qEnvironmentVariable("OMAMOX_RUNTIME_DIR").trimmed();
        if (runRoot.isEmpty()) {
            const QString xdg = qEnvironmentVariable("XDG_RUNTIME_DIR").trimmed();
            runRoot = xdg.isEmpty()
                ? QStringLiteral("/tmp/omamox")
                : QDir(xdg).filePath(QStringLiteral("omamox"));
        }
        out.insert(QStringLiteral("vncLocalSocket"),
                   QDir(runRoot).filePath(QStringLiteral("vms/%1/vnc.sock").arg(runtimeName)));
    } else if (host.isRemoteSsh()) {
        if (m_tunnelState == TunnelState::Ready && m_tunnelTcpPort != 0) {
            out.insert(QStringLiteral("vncWsUrl"),
                       QStringLiteral("ws://127.0.0.1:%1/api/v1/vms/%2/ws/vnc")
                           .arg(m_tunnelTcpPort)
                           .arg(urlEncodeSegment(vmName)));
            out.insert(QStringLiteral("vncToken"), m_tunnelTcpToken);
        }
    } else if (!host.url.isEmpty()) {
        QString base = host.url.trimmed();
        while (base.endsWith(QLatin1Char('/'))) base.chop(1);
        if (base.startsWith(QStringLiteral("https://"), Qt::CaseInsensitive)) {
            base.replace(0, 8, QStringLiteral("wss://"));
        } else if (base.startsWith(QStringLiteral("http://"), Qt::CaseInsensitive)) {
            base.replace(0, 7, QStringLiteral("ws://"));
        }
        out.insert(QStringLiteral("vncWsUrl"),
                   QStringLiteral("%1/api/v1/vms/%2/ws/vnc").arg(base, urlEncodeSegment(vmName)));
        out.insert(QStringLiteral("vncToken"), host.token);
    }

    return out;
}

QString OmamoxController::formatBytes(double bytes) const {
    if (bytes <= 0.0) return QStringLiteral("0 B");
    static const char* kUnits[] = {"B", "KB", "MB", "GB", "TB"};
    int unit = 0;
    double val = bytes;
    while (val >= 1024.0 && unit < 4) {
        val /= 1024.0;
        ++unit;
    }
    return QStringLiteral("%1 %2").arg(val >= 10.0 || unit == 0 ? QString::number(val, 'f', 0)
                                                               : QString::number(val, 'f', 1),
                                       QLatin1String(kUnits[unit]));
}

} // namespace omamox
