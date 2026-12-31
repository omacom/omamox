#pragma once

#include "api_client.h"
#include "host_store.h"

#include <QJsonObject>
#include <QObject>
#include <QString>
#include <QTimer>
#include <QVariantList>
#include <QVariantMap>

class QProcess;

namespace omamox {

class OmamoxController : public QObject {
    Q_OBJECT
    Q_PROPERTY(QVariantList hosts READ hosts NOTIFY hostsChanged)
    Q_PROPERTY(QString activeHostId READ activeHostId NOTIFY hostsChanged)
    Q_PROPERTY(QVariantMap activeHost READ activeHost NOTIFY hostsChanged)
    Q_PROPERTY(bool connected READ connected NOTIFY connectionChanged)
    Q_PROPERTY(QString connectionError READ connectionError NOTIFY connectionChanged)
    Q_PROPERTY(bool loading READ loading NOTIFY loadingChanged)
    Q_PROPERTY(QString busyAction READ busyAction NOTIFY busyActionChanged)

    Q_PROPERTY(QVariantMap hostInfo READ hostInfo NOTIFY hostInfoChanged)
    Q_PROPERTY(QVariantList vms READ vms NOTIFY vmsChanged)
    Q_PROPERTY(QString selectedVmName READ selectedVmName NOTIFY selectedVmChanged)
    Q_PROPERTY(QVariantMap selectedVm READ selectedVm NOTIFY selectedVmChanged)
    Q_PROPERTY(QVariantList snapshots READ snapshots NOTIFY snapshotsChanged)
    Q_PROPERTY(QVariantList images READ images NOTIFY imagesChanged)
    Q_PROPERTY(QVariantList baseTemplates READ baseTemplates NOTIFY imagesChanged)
    Q_PROPERTY(QVariantList installerIsos READ installerIsos NOTIFY imagesChanged)
    Q_PROPERTY(QVariantMap imageUpdate READ imageUpdate NOTIFY imageUpdateChanged)
    Q_PROPERTY(bool pullActive READ pullActive NOTIFY pullChanged)
    Q_PROPERTY(QString pullName READ pullName NOTIFY pullChanged)
    Q_PROPERTY(double pullPercent READ pullPercent NOTIFY pullChanged)
    Q_PROPERTY(double pullBytesDone READ pullBytesDone NOTIFY pullChanged)
    Q_PROPERTY(double pullBytesTotal READ pullBytesTotal NOTIFY pullChanged)
    Q_PROPERTY(QString pullError READ pullError NOTIFY pullChanged)
    Q_PROPERTY(QVariantList presets READ presets NOTIFY presetsChanged)
    Q_PROPERTY(QVariantList recipes READ recipes NOTIFY recipesChanged)
    Q_PROPERTY(QVariantMap pool READ pool NOTIFY poolChanged)
    Q_PROPERTY(QVariantMap defaults READ defaults NOTIFY defaultsChanged)
    Q_PROPERTY(bool defaultsSupported READ defaultsSupported NOTIFY defaultsChanged)

    Q_PROPERTY(bool recording READ recording NOTIFY recordingChanged)
    Q_PROPERTY(QString recordingPath READ recordingPath NOTIFY recordingChanged)

    Q_PROPERTY(QString toastMessage READ toastMessage NOTIFY toastChanged)
    Q_PROPERTY(bool toastIsError READ toastIsError NOTIFY toastChanged)
    Q_PROPERTY(bool altHeld READ altHeld NOTIFY altHeldChanged)

    Q_PROPERTY(bool startupOpenNew READ startupOpenNew NOTIFY startupOptionsChanged)
    Q_PROPERTY(bool startupOpenTemplates READ startupOpenTemplates NOTIFY startupOptionsChanged)
    Q_PROPERTY(QString startupVmName READ startupVmName NOTIFY startupOptionsChanged)
    Q_PROPERTY(QString startupTab READ startupTab NOTIFY startupOptionsChanged)

public:
    explicit OmamoxController(const QString& hostsConfigPath = QString(),
                              bool autoStartPolling = true,
                              QObject* parent = nullptr);
    ~OmamoxController() override;

    QVariantList hosts() const { return m_hostStore.hostsVariant(); }
    QString activeHostId() const { return m_hostStore.activeHostId(); }
    QVariantMap activeHost() const { return m_hostStore.activeHost().toVariantMap(); }
    bool connected() const { return m_connected; }
    QString connectionError() const { return m_connectionError; }
    bool loading() const { return m_loading; }
    QString busyAction() const { return m_busyAction; }

    QVariantMap hostInfo() const { return m_hostInfo; }
    QVariantList vms() const { return m_vms; }
    QString selectedVmName() const { return m_selectedVmName; }
    QVariantMap selectedVm() const;
    QVariantList snapshots() const { return m_snapshots; }
    QVariantList images() const { return m_images; }
    QVariantList baseTemplates() const;
    QVariantList installerIsos() const;
    QVariantMap imageUpdate() const { return m_imageUpdate; }
    bool pullActive() const { return m_pullActive; }
    QString pullName() const { return m_pullName; }
    double pullPercent() const { return m_pullPercent; }
    double pullBytesDone() const { return m_pullBytesDone; }
    double pullBytesTotal() const { return m_pullBytesTotal; }
    QString pullError() const { return m_pullError; }
    QVariantList presets() const { return m_presets; }
    QVariantList recipes() const { return m_recipes; }
    QVariantMap pool() const { return m_pool; }
    QVariantMap defaults() const { return m_defaults; }
    bool defaultsSupported() const { return m_defaultsSupported; }

    bool recording() const { return m_recording; }
    QString recordingPath() const { return m_recordingPath; }

    QString toastMessage() const { return m_toastMessage; }
    bool toastIsError() const { return m_toastIsError; }
    bool altHeld() const { return m_altHeld; }
    bool startupOpenNew() const { return m_startupOpenNew; }
    bool startupOpenTemplates() const { return m_startupOpenTemplates; }
    QString startupVmName() const { return m_startupVmName; }
    QString startupTab() const { return m_startupTab; }
    void setStartupOptions(bool openNew, const QString& vmName, const QString& tab, bool openTemplates = false);
    void setLocalDaemonAutoStartCommand(const QString& program, const QStringList& args);
    void setSshProgram(const QString& program);
    void seedPreviewState(const QVariantMap& hostInfo, const QVariantList& vms, const QString& selectedVmName = QString());
    bool eventFilter(QObject* watched, QEvent* event) override;

    // Host management
    Q_INVOKABLE void selectHost(const QString& id);
    Q_INVOKABLE void addHost(const QString& sshHost, const QString& name = QString());
    Q_INVOKABLE void updateHost(const QString& id, const QString& sshHost, const QString& name = QString());
    Q_INVOKABLE void removeHost(const QString& id);
    Q_INVOKABLE void refreshAll();

    // VM actions
    Q_INVOKABLE void selectVm(const QString& name);
    Q_INVOKABLE void createVm(const QVariantMap& params);
    Q_INVOKABLE void startVm(const QString& name);
    Q_INVOKABLE void stopVm(const QString& name, bool force = false);
    Q_INVOKABLE void restartVm(const QString& name);
    Q_INVOKABLE void pauseVm(const QString& name);
    Q_INVOKABLE void resumeVm(const QString& name);
    Q_INVOKABLE void deleteVm(const QString& name, bool force = false);
    Q_INVOKABLE void sealVm(const QString& name, const QString& imageName, const QString& description);
    Q_INVOKABLE void launchControl(const QString& name, bool headless = false);

    // Recording & Screenshot
    Q_INVOKABLE void refreshRecordStatus(const QString& name);
    Q_INVOKABLE void toggleRecording(const QString& name);
    Q_INVOKABLE void takeScreenshot(const QString& name);

    // Snapshots
    Q_INVOKABLE void refreshSnapshots(const QString& vmName);
    Q_INVOKABLE void createSnapshot(const QString& vmName,
                                    const QString& snapName,
                                    bool diskOnly = false,
                                    int keep = 0);
    Q_INVOKABLE void pruneSnapshots(const QString& vmName, int keep);
    Q_INVOKABLE void restoreSnapshot(const QString& vmName, const QString& snapName);
    Q_INVOKABLE void deleteSnapshot(const QString& vmName, const QString& snapName);

    // Images / Templates
    Q_INVOKABLE void refreshImages();
    Q_INVOKABLE void pullImage(const QString& url = QStringLiteral("omarchy-cloud"));
    Q_INVOKABLE void checkImageUpdate(bool refresh = false);
    Q_INVOKABLE void pullImageUpdate();
    Q_INVOKABLE void deleteImage(const QString& name);

    // Defaults & Pool
    Q_INVOKABLE void saveDefaults(const QVariantMap& newDefaults);
    Q_INVOKABLE void setPoolTarget(int target, const QString& image);

    // Utilities
    Q_INVOKABLE void copyToClipboard(const QString& text);
    Q_INVOKABLE void clearToast();
    Q_INVOKABLE void consumeStartupOpenNew();
    Q_INVOKABLE void consumeStartupOpenTemplates();
    Q_INVOKABLE void consumeStartupTab();
    Q_INVOKABLE QString sshCommandForVm(const QVariantMap& vm) const;
    Q_INVOKABLE QString gliffCommandForVm(const QVariantMap& vm) const;
    Q_INVOKABLE QVariantMap terminalCommand(const QString& vmName, const QString& mode = QStringLiteral("ssh")) const;
    Q_INVOKABLE QVariantMap desktopSpec(const QString& vmName) const;
    Q_INVOKABLE QString formatBytes(double bytes) const;

signals:
    void hostsChanged();
    void connectionChanged();
    void loadingChanged();
    void busyActionChanged();
    void hostInfoChanged();
    void vmsChanged();
    void selectedVmChanged();
    void snapshotsChanged();
    void imagesChanged();
    void imageUpdateChanged();
    void pullChanged();
    void presetsChanged();
    void recipesChanged();
    void poolChanged();
    void defaultsChanged();
    void recordingChanged();
    void toastChanged();
    void altHeldChanged();
    void startupOptionsChanged();
    void vmCreated(const QString& name);
    void vmDeleted(const QString& name);

private:
    void pollTick();
    void fetchHostInfo(quint64 gen);
    void fetchVms(quint64 gen);
    void fetchImages(quint64 gen);
    void fetchImageUpdate(quint64 gen, bool refresh);
    void fetchPulls(quint64 gen);
    void startImagePullRequest(const QString& endpoint,
                               const QJsonObject& body,
                               const QString& initialName,
                               const QString& errorPrefix);
    void tryAutoStartLocalDaemon(quint64 gen);
    void fetchPresets(quint64 gen);
    void fetchRecipes(quint64 gen);
    void fetchPool(quint64 gen);
    void fetchDefaults(quint64 gen);
    void fetchAllForTarget(quint64 gen);
    void applyTargetHost();
    void startSshTunnel(const HostConfig& host, quint64 gen);
    void launchSshTunnelProcess(const HostConfig& host,
                                const QString& forwardSpec,
                                const QStringList& extraArgs,
                                quint64 gen,
                                quint64 tunnelGen);
    void checkSshTunnelReady(quint64 gen, quint64 tunnelGen);
    void failSshTunnel(quint64 gen, const QString& message);
    void stopSshTunnel(bool syncWait = false);
    void postVmAction(const QString& name,
                      const QString& action,
                      const QString& busyLabel,
                      const QString& doneVerb,
                      const QJsonObject& body = {},
                      int timeoutMs = 30000);
    void showToast(const QString& msg, bool isError = false);
    void setLoading(bool loading);
    void beginBusy(const QString& action);
    void endBusy(const QString& action);
    void clearBusy();
    QVariantMap findVmByName(const QString& name) const;
    void applyVmList(const QVariantList& list);
    QString localSshConfigPath() const;

    struct VmSshTarget {
        QString user;
        QString tailscaleHost;
        bool useTailscale = false;
        bool useTailscaleSsh = false;
    };
    VmSshTarget vmSshTarget(const QVariantMap& vm) const;

    HostStore m_hostStore;
    QTimer m_pollTimer;
    QTimer m_toastTimer;

    quint64 m_generation = 0;
    bool m_hostPollInFlight = false;
    bool m_connected = false;
    QString m_connectionError;
    bool m_loading = false;
    QString m_busyAction;
    QStringList m_busyActions;

    QVariantMap m_hostInfo;
    QVariantList m_vms;
    QString m_selectedVmName;
    QVariantList m_snapshots;
    QVariantList m_images;
    QVariantMap m_imageUpdate;
    bool m_pullActive = false;
    QString m_pullJobId;
    QString m_pullName;
    double m_pullPercent = 0.0;
    double m_pullBytesDone = 0.0;
    double m_pullBytesTotal = 0.0;
    QString m_pullError;
    QVariantList m_presets;
    QVariantList m_recipes;
    QVariantMap m_pool;
    QVariantMap m_defaults;
    bool m_defaultsSupported = true;

    bool m_recording = false;
    QString m_recordingPath;

    QString m_toastMessage;
    bool m_toastIsError = false;
    bool m_altHeld = false;
    bool m_startupOpenNew = false;
    bool m_startupOpenTemplates = false;
    QString m_startupVmName;
    QString m_startupTab;

    bool m_localDaemonStartAttempted = false;
    bool m_localDaemonStartInFlight = false;
    QString m_daemonStartProgram = QStringLiteral("systemctl");
    QStringList m_daemonStartArgs = {
        QStringLiteral("--user"),
        QStringLiteral("enable"),
        QStringLiteral("--now"),
        QStringLiteral("omamox.service"),
    };

    enum class TunnelState {
        Idle,
        Probing,
        Connecting,
        Ready,
        Failed,
    };

    TunnelState m_tunnelState = TunnelState::Idle;
    quint64 m_tunnelGen = 0;
    QString m_tunnelSshHost;
    QProcess* m_sshProc = nullptr;
    QTimer m_tunnelReadyTimer;
    int m_tunnelReadyChecks = 0;
    bool m_tunnelTcpProbeInFlight = false;
    QString m_tunnelLocalSockPath;
    quint16 m_tunnelTcpPort = 0;
    QString m_tunnelTcpToken;
    QByteArray m_tunnelStderr;
    QString m_sshProgram = QStringLiteral("ssh");

    // Must be last so in-flight requests are aborted before controller state is destroyed.
    ApiClient m_api;
};

} // namespace omamox
