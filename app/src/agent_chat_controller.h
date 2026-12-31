#pragma once

#include <QHash>
#include <QJsonObject>
#include <QMap>
#include <QObject>
#include <QProcess>
#include <QString>
#include <QStringList>
#include <QVariantList>
#include <QVariantMap>
#include <functional>

class QQuickTextDocument;
class QTextDocument;

namespace omamox {

struct AgentCommandSpec {
    QString program;
    QStringList args;
    QMap<QString, QString> extraEnv;
    QString format;        // "claude" | "codex" | "agy" | "opencode" | "pi"
    QString mcpConfigJson; // Non-empty for claude; written to temp file before launch
    QString error;         // Non-empty if command could not be constructed
};

struct ActivityItem {
    QString id;
    QString label;
    QString state; // "running" | "done" | "error"
};

struct ToolDraft {
    QString id;
    QString name;
    QString rawJson;
    QString lastLabel;
};

struct StreamParseState {
    QString sessionId;
    QString text;
    QString thinking;
    QString statusText;
    QList<ActivityItem> activities;

    bool sawDelta = false;
    bool sawMsgText = false;
    bool sawMsgThinking = false;
    bool needTextBreak = false;
    bool needThinkingBreak = false;
    int lastAgyStep = -1;
    QHash<int, ToolDraft> toolDrafts;
    QHash<QString, QString> snapshots; // key -> last snapshot text (for codex)
};

class AgentChatController : public QObject {
    Q_OBJECT
    Q_PROPERTY(QVariantList agents READ agents NOTIFY agentsChanged)
    Q_PROPERTY(QString selectedAgent READ selectedAgent NOTIFY selectedAgentChanged)
    Q_PROPERTY(QVariantList models READ models NOTIFY modelsChanged)
    Q_PROPERTY(QString selectedModel READ selectedModel NOTIFY selectedModelChanged)
    Q_PROPERTY(QVariantList messages READ messages NOTIFY messagesChanged)
    Q_PROPERTY(bool busy READ busy NOTIFY busyChanged)
    Q_PROPERTY(QString busyVmName READ busyVmName NOTIFY busyChanged)
    Q_PROPERTY(QString statusText READ statusText NOTIFY statusTextChanged)
    Q_PROPERTY(QString activeVmName READ activeVmName NOTIFY activeVmChanged)

public:
    explicit AgentChatController(bool autoDiscover = true, QObject* parent = nullptr);
    ~AgentChatController() override;

    QVariantList agents() const { return m_agents; }
    QString selectedAgent() const { return m_selectedAgent; }
    QVariantList models() const { return m_models; }
    QString selectedModel() const { return m_selectedModel; }
    QVariantList messages() const;
    bool busy() const { return m_busy; }
    QString busyVmName() const { return m_busy ? m_activeRunVmName : QString(); }
    QString statusText() const;
    QString activeVmName() const { return m_activeVm.value(QStringLiteral("name")).toString(); }

    Q_INVOKABLE void setActiveVm(const QVariantMap& vmMap, const QVariantMap& hostMap);
    Q_INVOKABLE void selectAgent(const QString& id);
    Q_INVOKABLE void selectModel(const QString& id);
    Q_INVOKABLE void sendMessage(const QString& text);
    Q_INVOKABLE void stop();
    Q_INVOKABLE void clearSession();
    Q_INVOKABLE void clearSessionForVm(const QString& vmName);
    Q_INVOKABLE static void renderMarkdown(QQuickTextDocument* quickDoc,
                                           const QString& markdown,
                                           const QVariantMap& style);
    static void applyMarkdownToDocument(QTextDocument* doc,
                                        const QString& markdown,
                                        const QVariantMap& style);

    // Pure helpers exposed for unit testing
    static bool isValidModelId(const QString& model);
    static QString formatToolStatus(const QString& name, const QJsonObject& input);
    static QJsonObject extractPartialToolInput(const QString& raw);
    static QVariantList parseAgyModelsOutput(const QString& stdoutText);
    static QVariantList parseOpencodeModelsOutput(const QString& stdoutText);
    static QVariantList parsePiModelsOutput(const QString& stdoutText);
    static QVariantList parseCodexModelsJson(const QByteArray& rawJson);
    static QVariantList parseLocalStatusModels(const QByteArray& statusJson, const QByteArray& networkJson);
    static QString pickDefaultModel(const QVariantList& models, const QString& preferred);

    static AgentCommandSpec buildCommand(const QString& agentId,
                                         const QString& userPrompt,
                                         const QString& sessionId,
                                         const QString& model,
                                         const QVariantMap& vmMap,
                                         const QVariantMap& hostMap,
                                         const QString& mcpConfigPath = QString(),
                                         const QString& accountHome = QString(),
                                         const QStringList& localOverlay = {});

    static void parseNdjsonLine(const QString& format, const QString& line, StreamParseState& state);

    // Helper for tests and offscreen visual verification
    void seedPreviewConversation(const QString& vmName,
                                 const QString& agentId = QStringLiteral("claude"),
                                 const QString& modelId = QStringLiteral("opus"));

signals:
    void agentsChanged();
    void selectedAgentChanged();
    void modelsChanged();
    void selectedModelChanged();
    void messagesChanged();
    void busyChanged();
    void statusTextChanged();
    void activeVmChanged();

private:
    struct VmChatSession {
        QString sessionId;
        QString sessionAgent;
        QVariantList messages;
    };

    void discoverAgents();
    void fetchDefaultAgentAsync();
    void refreshNetworkModelsAsync();
    void fetchModelsForAgent(const QString& agentId);
    void applyFetchedModels(const QString& agentId, const QVariantList& list, const QString& preferredDefault);
    void fetchAccountHomeAsync(const QString& agentId, std::function<void(const QString&)> cb);

    void launchPreparedTurn(const QString& vmKey,
                            const QString& agentId,
                            const QString& userPrompt,
                            const QString& sessionId,
                            const QString& model,
                            const QVariantMap& vmMap,
                            const QVariantMap& hostMap,
                            const QStringList& localOverlay = {});
    void handleProcessOutput();
    void handleProcessFinished(int exitCode, QProcess::ExitStatus exitStatus);
    void syncStreamStateToMessage();
    void finishActiveRun(bool failed, const QString& errorMessage);
    void cleanupTempMcpConfig();
    void setStatusText(const QString& status);
    void setBusy(bool busy);

    static QString vmKeyFor(const QVariantMap& vmMap, const QVariantMap& hostMap);
    static QString omarchyBinPath(const QString& cmd);
    static QString piAgentDir();
    static bool hasPiConfigured();
    static QString readDefaultModelFromDisk(const QString& agentId, const QString& accountHome, const QVariantList& models);

    QVariantList m_agents;
    QString m_selectedAgent;
    bool m_userPickedAgent = false;
    QVariantList m_models;
    QString m_selectedModel;
    QHash<QString, QVariantList> m_modelCache;
    QHash<QString, QString> m_selectedModelByAgent;
    QHash<QString, QString> m_accountHomes;

    QVariantMap m_activeVm;
    QVariantMap m_activeHost;
    QString m_activeVmKey;
    QHash<QString, VmChatSession> m_sessions;
    int m_nextMessageId = 1;

    QProcess* m_process = nullptr;
    QString m_activeRunVmKey;
    QString m_activeRunVmName;
    QString m_activeRunFormat;
    int m_activeAssistantIndex = -1;
    StreamParseState m_streamState;
    QByteArray m_stdoutBuf;
    QString m_stderrBuf;
    QString m_tempMcpConfigPath;
    bool m_busy = false;
    bool m_stopping = false;
    QString m_statusText;
    quint64 m_runGeneration = 0;
};

} // namespace omamox
