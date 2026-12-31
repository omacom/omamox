#include "agent_chat_controller.h"

#include <QColor>
#include <QCoreApplication>
#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QFont>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QProcessEnvironment>
#include <QQuickTextDocument>
#include <QRegularExpression>
#include <QStandardPaths>
#include <QTemporaryFile>
#include <QTextBlock>
#include <QTextCursor>
#include <QTextDocument>
#include <QTextFrame>
#include <QTextList>
#include <QTextTable>
#include <QTimer>
#include <functional>

namespace omamox {

namespace {

struct AgentDef {
    const char* id;
    const char* label;
    const char* bin;
};

constexpr AgentDef kSupportedAgents[] = {
    {"agy", "Antigravity", "agy"},
    {"claude", "Claude Code", "claude"},
    {"codex", "Codex", "codex"},
    {"opencode", "OpenCode", "opencode"},
    {"pi", "Pi", "pi"},
};

constexpr const char* kPiProviderEnvVars[] = {
    "ANTHROPIC_API_KEY", "ANTHROPIC_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
    "OPENAI_API_KEY", "AZURE_OPENAI_API_KEY",
    "GEMINI_API_KEY", "GOOGLE_API_KEY",
    "DEEPSEEK_API_KEY", "OPENROUTER_API_KEY", "XAI_API_KEY", "MISTRAL_API_KEY",
    "GROQ_API_KEY", "CEREBRAS_API_KEY", "FIREWORKS_API_KEY", "TOGETHER_API_KEY",
    "HF_TOKEN", "COPILOT_GITHUB_TOKEN", "OPENCODE_API_KEY",
    "ZAI_API_KEY", "ZAI_CODING_CN_API_KEY", "MINIMAX_API_KEY", "MINIMAX_CN_API_KEY",
    "KIMI_API_KEY", "MOONSHOT_API_KEY", "NVIDIA_API_KEY", "AI_GATEWAY_API_KEY",
    "BASETEN_API_KEY", "META_API_KEY", "ANT_LING_API_KEY", "RADIUS_API_KEY",
    "TYPESAFE_API_KEY", "QWEN_TOKEN_PLAN_TEAM_API_KEY",
    "AWS_ACCESS_KEY_ID", "AWS_BEARER_TOKEN_BEDROCK",
};

QVariantMap makeOption(const QString& id, const QString& label, bool running = false) {
    QVariantMap m;
    m.insert(QStringLiteral("id"), id);
    m.insert(QStringLiteral("label"), label);
    if (running) {
        m.insert(QStringLiteral("running"), true);
    }
    return m;
}

QByteArray readFileBytes(const QString& path) {
    QFile f(path);
    if (!f.open(QIODevice::ReadOnly)) {
        return {};
    }
    return f.readAll();
}

QString stateDir() {
    const QString xdg = qEnvironmentVariable("XDG_STATE_HOME").trimmed();
    return xdg.isEmpty() ? QDir::home().filePath(QStringLiteral(".local/state")) : xdg;
}

QString localModelsDir() {
    return QDir(stateDir()).filePath(QStringLiteral("omarchy/agent-local"));
}

QString readPinnedLocalModel() {
    const QString path = QDir::home().filePath(QStringLiteral(".config/omarchy/defaults/local-model"));
    return QString::fromUtf8(readFileBytes(path)).trimmed();
}

QString tomlEscapeString(const QString& s) {
    QString out;
    out.reserve(s.size() + 2);
    out.append(QLatin1Char('"'));
    for (const QChar c : s) {
        if (c == QLatin1Char('\\')) out.append(QStringLiteral("\\\\"));
        else if (c == QLatin1Char('"')) out.append(QStringLiteral("\\\""));
        else if (c == QLatin1Char('\n')) out.append(QStringLiteral("\\n"));
        else if (c == QLatin1Char('\r')) out.append(QStringLiteral("\\r"));
        else if (c == QLatin1Char('\t')) out.append(QStringLiteral("\\t"));
        else out.append(c);
    }
    out.append(QLatin1Char('"'));
    return out;
}

QString tomlStringArray(const QStringList& items) {
    QStringList escaped;
    escaped.reserve(items.size());
    for (const QString& item : items) {
        escaped.append(tomlEscapeString(item));
    }
    return QLatin1Char('[') + escaped.join(QLatin1Char(',')) + QLatin1Char(']');
}

QString resolveOmamoxExecutable() {
    if (const QString found = QStandardPaths::findExecutable(QStringLiteral("omamox")); !found.isEmpty()) {
        return found;
    }
    if (QCoreApplication::instance()) {
        const QString sibling = QDir(QCoreApplication::applicationDirPath()).filePath(QStringLiteral("omamox"));
        if (QFileInfo::exists(sibling)) {
            return sibling;
        }
    }
    return QStringLiteral("omamox");
}

struct McpServerCommand {
    QString program;
    QStringList args;
};

McpServerCommand omamoxMcpCommand(const QString& vmName, const QVariantMap& hostMap) {
    const bool isLocal = hostMap.value(QStringLiteral("isLocal"), true).toBool();
    const QString sshHost = hostMap.value(QStringLiteral("sshHost")).toString().trimmed();
    if (!isLocal && !sshHost.isEmpty()) {
        QStringList args{
            QStringLiteral("-T"),
            QStringLiteral("-o"), QStringLiteral("BatchMode=yes"),
            sshHost,
            QStringLiteral("omamox"),
            QStringLiteral("mcp"),
        };
        if (!vmName.trimmed().isEmpty()) {
            args << QStringLiteral("--vm") << vmName.trimmed();
        }
        return {QStringLiteral("ssh"), args};
    }

    QStringList args;
    const QString url = hostMap.value(QStringLiteral("url")).toString().trimmed();
    const QString token = hostMap.value(QStringLiteral("token")).toString().trimmed();
    if (!isLocal && !url.isEmpty()) {
        args << QStringLiteral("--addr") << url;
        if (!token.isEmpty()) {
            args << QStringLiteral("--token") << token;
        }
    }
    args << QStringLiteral("mcp");
    if (!vmName.trimmed().isEmpty()) {
        args << QStringLiteral("--vm") << vmName.trimmed();
    }
    return {resolveOmamoxExecutable(), args};
}

QString buildVmContextPrompt(const QVariantMap& vmMap, const QVariantMap& hostMap, bool hasMcp) {
    const QString vmName = vmMap.value(QStringLiteral("name")).toString().trimmed();
    const QString state = vmMap.value(QStringLiteral("state")).toString().trimmed();
    const QString image = vmMap.value(QStringLiteral("image")).toString().trimmed();
    const int vcpus = vmMap.value(QStringLiteral("vcpus")).toInt();
    const int memMb = vmMap.value(QStringLiteral("memory_mb")).toInt();
    const QString tsDns = vmMap.value(QStringLiteral("tailscale_dns")).toString().trimmed();
    const QString tsIp = vmMap.value(QStringLiteral("tailscale_ip")).toString().trimmed();
    const bool isLocal = hostMap.value(QStringLiteral("isLocal"), true).toBool();
    const QString hostName = hostMap.value(QStringLiteral("name"), QStringLiteral("Local")).toString().trimmed();
    const QString sshHost = hostMap.value(QStringLiteral("sshHost")).toString().trimmed();
    const QString hostUrl = hostMap.value(QStringLiteral("url")).toString().trimmed();

    QStringList facts;
    if (!state.isEmpty()) facts << QStringLiteral("state=%1").arg(state);
    if (!image.isEmpty()) facts << QStringLiteral("image=%1").arg(image);
    if (vcpus > 0) facts << QStringLiteral("%1 vCPU").arg(vcpus);
    if (memMb > 0) facts << QStringLiteral("%1 MB RAM").arg(memMb);
    if (!tsDns.isEmpty()) facts << QStringLiteral("tailscale=%1").arg(tsDns);
    else if (!tsIp.isEmpty()) facts << QStringLiteral("tailscale=%1").arg(tsIp);
    if (!isLocal && !sshHost.isEmpty()) facts << QStringLiteral("host=%1 (%2)").arg(hostName, sshHost);
    else if (!isLocal && !hostUrl.isEmpty()) facts << QStringLiteral("host=%1 (%2)").arg(hostName, hostUrl);

    QString ctx = QStringLiteral("You are assisting the user inside Virtual Omarchy (Omamox) with VM \"%1\"").arg(vmName);
    if (!facts.isEmpty()) {
        ctx += QStringLiteral(" (%1)").arg(facts.join(QStringLiteral(", ")));
    }
    ctx += QStringLiteral(".\n");

    if (hasMcp) {
        ctx += QStringLiteral(
            "An Omamox MCP server is attached and pre-scoped to VM \"%1\". "
            "Use its tools directly (vm_exec, vm_screenshot, vm_mouse, vm_type, vm_send_keys, "
            "vm_wait, vm_logs, vm_file_read, vm_file_write, vm_snapshot_create, vm_snapshot_restore, "
            "vm_record_start, vm_record_stop). Be concise and confirm actions clearly.").arg(vmName);
    } else {
        QString prefix = QStringLiteral("omamox");
        if (!isLocal && !sshHost.isEmpty()) {
            prefix = QStringLiteral("ssh %1 omamox").arg(sshHost);
        } else if (!isLocal && !hostUrl.isEmpty()) {
            prefix = QStringLiteral("omamox --addr %1").arg(hostUrl);
        }
        ctx += QStringLiteral(
            "Drive VM \"%1\" using the Omamox CLI:\n"
            "- %2 exec %1 -- <command>\n"
            "- %2 screenshot %1\n"
            "- %2 click %1 <x> <y> / %2 mouse %1 ...\n"
            "- %2 type %1 <text> / %2 send-key %1 <keys...>\n"
            "- %2 file read|write %1 <guest-path>\n"
            "- %2 wait %1 [--for agent|running|ssh]\n"
            "- %2 snap create|restore|ls %1 [name]\n"
            "- %2 record start|stop|status %1\n"
            "Be concise and confirm actions clearly.").arg(vmName, prefix);
    }
    return ctx;
}

QString stripMcpPrefix(const QString& name) {
    if (name.startsWith(QStringLiteral("mcp__"))) {
        const int idx = name.indexOf(QStringLiteral("__"), 5);
        if (idx > 5 && idx + 2 < name.size()) {
            return name.mid(idx + 2);
        }
    }
    return name;
}

QString formatCodexFileChange(const QJsonArray& changes) {
    if (changes.isEmpty()) {
        return QStringLiteral("Updating files");
    }
    QStringList files;
    for (const QJsonValue& v : changes) {
        const QString p = v.toObject().value(QStringLiteral("path")).toString();
        if (!p.isEmpty()) {
            files.append(QFileInfo(p).fileName());
        }
    }
    if (files.size() == 1) {
        const QString kind = changes.first().toObject().value(QStringLiteral("kind")).toString().toLower();
        return (kind == QLatin1String("add") || kind == QLatin1String("create")
                    ? QStringLiteral("Writing ")
                    : QStringLiteral("Editing ")) + files.first();
    }
    return files.size() > 1
        ? QStringLiteral("Updating %1 files").arg(files.size())
        : QStringLiteral("Updating files");
}

void upsertActivity(StreamParseState& state, const QString& id, const QString& label, const QString& actState) {
    if (id.isEmpty() && label.isEmpty()) {
        return;
    }
    const QString key = id.isEmpty() ? label : id;
    for (ActivityItem& item : state.activities) {
        if (item.id == key) {
            if (!label.isEmpty()) {
                item.label = label;
            }
            if (!actState.isEmpty()) {
                item.state = actState;
            }
            if (item.state == QLatin1String("running") && !item.label.isEmpty()) {
                state.statusText = item.label;
            }
            return;
        }
    }
    if (label.isEmpty()) {
        return;
    }
    ActivityItem item;
    item.id = key;
    item.label = label;
    item.state = actState.isEmpty() ? QStringLiteral("running") : actState;
    state.activities.append(item);
    if (item.state == QLatin1String("running")) {
        state.statusText = item.label;
    }
}

void finishRunningActivities(StreamParseState& state, const QString& finalState = QStringLiteral("done")) {
    for (ActivityItem& item : state.activities) {
        if (item.state == QLatin1String("running")) {
            item.state = finalState;
        }
    }
}

void emitDeltaText(StreamParseState& state, const QString& delta) {
    if (delta.isEmpty()) return;
    if (state.needTextBreak && !state.text.isEmpty() && !state.text.endsWith(QStringLiteral("\n\n"))) {
        state.text += state.text.endsWith(QLatin1Char('\n')) ? QStringLiteral("\n") : QStringLiteral("\n\n");
    }
    state.needTextBreak = false;
    state.text += delta;
    state.sawDelta = true;
    state.sawMsgText = true;
}

void emitThinkingText(StreamParseState& state, const QString& delta) {
    if (delta.isEmpty()) return;
    if (state.needThinkingBreak && !state.thinking.isEmpty() && !state.thinking.endsWith(QStringLiteral("\n\n"))) {
        state.thinking += state.thinking.endsWith(QLatin1Char('\n')) ? QStringLiteral("\n") : QStringLiteral("\n\n");
    }
    state.needThinkingBreak = false;
    state.thinking += delta;
    state.sawMsgThinking = true;
    if (state.statusText.isEmpty()) {
        state.statusText = QStringLiteral("Thinking…");
    }
}

void emitSnapshotText(StreamParseState& state, const QString& kind, const QString& id, const QString& fullText) {
    const QString key = kind + QLatin1Char(':') + id;
    const QString prev = state.snapshots.value(key);
    QString delta;
    if (prev.isEmpty()) {
        if (kind == QLatin1String("thinking")) {
            state.needThinkingBreak = !state.thinking.isEmpty();
        } else {
            state.needTextBreak = !state.text.isEmpty();
        }
        delta = fullText;
    } else if (fullText.startsWith(prev)) {
        delta = fullText.mid(prev.size());
    } else if (fullText != prev) {
        if (kind == QLatin1String("thinking")) {
            state.needThinkingBreak = !state.thinking.isEmpty();
        } else {
            state.needTextBreak = !state.text.isEmpty();
        }
        delta = fullText;
    }
    state.snapshots.insert(key, fullText);
    if (delta.isEmpty()) return;
    if (kind == QLatin1String("thinking")) {
        emitThinkingText(state, delta);
    } else {
        emitDeltaText(state, delta);
    }
}

void startToolDraft(StreamParseState& state, int index, const QString& id, const QString& name) {
    ToolDraft draft;
    draft.id = id.isEmpty() ? QStringLiteral("tool-%1").arg(index) : id;
    draft.name = name;
    draft.lastLabel = AgentChatController::formatToolStatus(name, {});
    state.toolDrafts.insert(index, draft);
    if (!draft.lastLabel.isEmpty()) {
        upsertActivity(state, draft.id, draft.lastLabel, QStringLiteral("running"));
    }
}

void appendToolDraft(StreamParseState& state, int index, const QString& chunk) {
    auto it = state.toolDrafts.find(index);
    if (it == state.toolDrafts.end()) return;
    it->rawJson += chunk;
    const QJsonObject partial = AgentChatController::extractPartialToolInput(it->rawJson);
    if (partial.isEmpty()) return;
    const QString label = AgentChatController::formatToolStatus(it->name, partial);
    if (!label.isEmpty() && label != it->lastLabel) {
        it->lastLabel = label;
        upsertActivity(state, it->id, label, QStringLiteral("running"));
    }
}

QVariantList activitiesToVariant(const QList<ActivityItem>& items) {
    QVariantList out;
    out.reserve(items.size());
    for (const ActivityItem& item : items) {
        QVariantMap m;
        m.insert(QStringLiteral("id"), item.id);
        m.insert(QStringLiteral("label"), item.label);
        m.insert(QStringLiteral("state"), item.state);
        out.append(m);
    }
    return out;
}

} // namespace

AgentChatController::AgentChatController(bool autoDiscover, QObject* parent)
    : QObject(parent) {
    if (autoDiscover) {
        discoverAgents();
    }
}

AgentChatController::~AgentChatController() {
    m_process = nullptr;
    const QList<QProcess*> procs = findChildren<QProcess*>();
    for (QProcess* proc : procs) {
        proc->disconnect(this);
        if (proc->state() != QProcess::NotRunning) {
            proc->terminate();
            if (!proc->waitForFinished(300)) {
                proc->kill();
                proc->waitForFinished(300);
            }
        }
    }
    cleanupTempMcpConfig();
}

bool AgentChatController::isValidModelId(const QString& model) {
    static const QRegularExpression re(QStringLiteral("^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$"));
    return re.match(model).hasMatch();
}

QString AgentChatController::omarchyBinPath(const QString& cmd) {
    const QString omarchyPath = qEnvironmentVariable("OMARCHY_PATH").trimmed();
    if (!omarchyPath.isEmpty()) {
        const QString candidate = QDir(omarchyPath).filePath(QStringLiteral("bin/%1").arg(cmd));
        if (QFileInfo(candidate).isExecutable()) {
            return candidate;
        }
    }
    const QString inPath = QStandardPaths::findExecutable(cmd);
    if (!inPath.isEmpty()) {
        return inPath;
    }
    const QString fallback = QStringLiteral("/usr/share/omarchy/bin/%1").arg(cmd);
    return QFileInfo(fallback).isExecutable() ? fallback : QString();
}

QString AgentChatController::piAgentDir() {
    const QString envDir = qEnvironmentVariable("PI_CODING_AGENT_DIR").trimmed();
    return envDir.isEmpty() ? QDir::home().filePath(QStringLiteral(".pi/agent")) : envDir;
}

bool AgentChatController::hasPiConfigured() {
    for (const char* var : kPiProviderEnvVars) {
        if (!qEnvironmentVariable(var).trimmed().isEmpty()) {
            return true;
        }
    }
    const QString dir = piAgentDir();
    const QJsonDocument authDoc = QJsonDocument::fromJson(readFileBytes(QDir(dir).filePath(QStringLiteral("auth.json"))));
    if (authDoc.isObject()) {
        const QJsonObject obj = authDoc.object();
        for (auto it = obj.begin(); it != obj.end(); ++it) {
            const QJsonValue v = it.value();
            if ((v.isString() && !v.toString().trimmed().isEmpty()) ||
                (v.isObject() && !v.toObject().isEmpty())) {
                return true;
            }
        }
    }
    const QJsonDocument modelsDoc = QJsonDocument::fromJson(readFileBytes(QDir(dir).filePath(QStringLiteral("models.json"))));
    if (modelsDoc.isObject()) {
        const QJsonObject providers = modelsDoc.object().value(QStringLiteral("providers")).toObject();
        if (!providers.isEmpty()) {
            return true;
        }
    }
    return false;
}

QVariantList AgentChatController::parseLocalStatusModels(const QByteArray& statusJson, const QByteArray& networkJson) {
    QVariantList out;
    const QJsonObject statusModels = QJsonDocument::fromJson(statusJson).object().value(QStringLiteral("models")).toObject();
    for (auto it = statusModels.begin(); it != statusModels.end(); ++it) {
        const QString id = it.key();
        const QJsonObject info = it.value().toObject();
        const QString kind = info.value(QStringLiteral("kind")).toString();
        const QString unit = info.value(QStringLiteral("unit")).toString();
        const QString sub = info.value(QStringLiteral("sub_state")).toString();
        if (!isValidModelId(id)) continue;
        if (!kind.isEmpty() && kind != QLatin1String("text")) continue;
        if (unit == QLatin1String("installing") || unit == QLatin1String("removing")) continue;
        const QString name = info.value(QStringLiteral("name")).toString().trimmed();
        const bool running = (unit == QLatin1String("active") && sub == QLatin1String("running"));
        out.append(makeOption(id, name.isEmpty() ? id : name, running));
    }

    const QJsonObject netModels = QJsonDocument::fromJson(networkJson).object().value(QStringLiteral("models")).toObject();
    for (auto it = netModels.begin(); it != netModels.end(); ++it) {
        const QString id = it.key();
        const QJsonObject info = it.value().toObject();
        const QString kind = info.value(QStringLiteral("kind")).toString();
        if (!isValidModelId(id) || !id.contains(QLatin1Char('/'))) continue;
        if (!kind.isEmpty() && kind != QLatin1String("text")) continue;
        if (!info.value(QStringLiteral("paired")).toBool()) continue;
        if (info.value(QStringLiteral("unit")).toString() != QLatin1String("active")) continue;
        if (info.value(QStringLiteral("offline")).toBool()) continue;

        const QStringList parts = id.split(QLatin1Char('/'));
        const QString host = info.value(QStringLiteral("host")).toString().trimmed().isEmpty()
            ? parts.value(0).trimmed()
            : info.value(QStringLiteral("host")).toString().trimmed();
        QString name = info.value(QStringLiteral("name")).toString().trimmed();
        if (name.isEmpty()) name = info.value(QStringLiteral("recipe")).toString().trimmed();
        if (name.isEmpty()) name = parts.value(1).trimmed();
        if (name.isEmpty()) name = id;
        const QString label = host.isEmpty() ? name : QStringLiteral("%1 (%2)").arg(name, host);
        out.append(makeOption(id, label, true));
    }
    return out;
}

QVariantList AgentChatController::parseAgyModelsOutput(const QString& stdoutText) {
    static const QRegularExpression lineRe(QStringLiteral("^(\\S+)(?:\\t+|\\s{2,})(.+)$"));
    static const QRegularExpression effortRe(QStringLiteral("\\s*\\((Low|Medium|High|XHigh|Max)\\)\\s*$"),
                                             QRegularExpression::CaseInsensitiveOption);

    struct Entry {
        QString id;
        QString label;
        QString effort;
    };
    QList<Entry> ordered;
    QHash<QString, int> byLabel;

    for (const QString& raw : stdoutText.split(QLatin1Char('\n'))) {
        const QRegularExpressionMatch m = lineRe.match(raw.trimmed());
        if (!m.hasMatch()) continue;
        const QString id = m.captured(1).trimmed();
        const QString rawLabel = m.captured(2).trimmed();
        if (!isValidModelId(id)) continue;

        const QRegularExpressionMatch em = effortRe.match(rawLabel);
        const QString effort = em.hasMatch() ? em.captured(1).toLower() : QString();
        QString label = rawLabel;
        label.remove(effortRe);
        label = label.trimmed();
        if (label.isEmpty()) label = id;

        auto it = byLabel.constFind(label);
        if (it == byLabel.constEnd()) {
            byLabel.insert(label, ordered.size());
            ordered.append(Entry{id, label, effort});
        } else if (ordered[*it].effort == QLatin1String("low") && effort != QLatin1String("low")) {
            ordered[*it] = Entry{id, label, effort};
        }
    }

    QVariantList out;
    out.reserve(ordered.size());
    for (const Entry& e : ordered) {
        out.append(makeOption(e.id, e.label));
    }
    return out;
}

QVariantList AgentChatController::parseOpencodeModelsOutput(const QString& stdoutText) {
    QVariantList out;
    for (const QString& raw : stdoutText.split(QLatin1Char('\n'))) {
        const QString id = raw.trimmed();
        if (isValidModelId(id)) {
            out.append(makeOption(id, id));
        }
    }
    return out;
}

QVariantList AgentChatController::parsePiModelsOutput(const QString& stdoutText) {
    static const QRegularExpression headerRe(QStringLiteral("^provider\\s+model\\b"),
                                             QRegularExpression::CaseInsensitiveOption);
    static const QRegularExpression wsRe(QStringLiteral("\\s+"));

    QVariantList out;
    QSet<QString> seen;
    bool inTable = false;
    for (const QString& raw : stdoutText.split(QLatin1Char('\n'))) {
        const QString line = raw.trimmed();
        if (line.isEmpty()) continue;
        if (!inTable) {
            if (headerRe.match(line).hasMatch()) {
                inTable = true;
            }
            continue;
        }
        const QStringList cols = line.split(wsRe, Qt::SkipEmptyParts);
        if (cols.size() < 2) continue;
        const QString id = cols[0] + QLatin1Char('/') + cols[1];
        if (!isValidModelId(id) || seen.contains(id)) continue;
        seen.insert(id);
        out.append(makeOption(id, id));
    }
    return out;
}

QVariantList AgentChatController::parseCodexModelsJson(const QByteArray& rawJson) {
    QVariantList out;
    const QJsonArray arr = QJsonDocument::fromJson(rawJson).object().value(QStringLiteral("models")).toArray();
    for (const QJsonValue& v : arr) {
        const QJsonObject obj = v.toObject();
        QString id = obj.value(QStringLiteral("slug")).toString().trimmed();
        if (id.isEmpty()) id = obj.value(QStringLiteral("id")).toString().trimmed();
        if (!isValidModelId(id) || id.contains(QStringLiteral("auto-review"))) continue;
        const QString display = obj.value(QStringLiteral("display_name")).toString().trimmed();
        out.append(makeOption(id, display.isEmpty() ? id : display));
    }
    return out;
}

QString AgentChatController::pickDefaultModel(const QVariantList& models, const QString& preferred) {
    if (models.isEmpty()) return {};
    if (!preferred.isEmpty()) {
        for (const QVariant& v : models) {
            const QString id = v.toMap().value(QStringLiteral("id")).toString();
            if (id == preferred) return id;
        }
        const QString lower = preferred.toLower();
        for (const QVariant& v : models) {
            const QString id = v.toMap().value(QStringLiteral("id")).toString();
            const QString idLower = id.toLower();
            if (idLower.contains(lower) || lower.contains(idLower)) return id;
        }
    }
    return models.first().toMap().value(QStringLiteral("id")).toString();
}

QString AgentChatController::readDefaultModelFromDisk(const QString& agentId,
                                                      const QString& accountHome,
                                                      const QVariantList& models) {
    if (agentId == QLatin1String("claude")) {
        const QString dir = accountHome.isEmpty() ? QDir::home().filePath(QStringLiteral(".claude")) : accountHome;
        const QJsonObject settings = QJsonDocument::fromJson(readFileBytes(QDir(dir).filePath(QStringLiteral("settings.json")))).object();
        const QString m = settings.value(QStringLiteral("model")).toString().trimmed();
        return pickDefaultModel(models, m.isEmpty() ? QStringLiteral("opus") : m);
    }
    if (agentId == QLatin1String("codex")) {
        const QString dir = accountHome.isEmpty() ? QDir::home().filePath(QStringLiteral(".codex")) : accountHome;
        const QString toml = QString::fromUtf8(readFileBytes(QDir(dir).filePath(QStringLiteral("config.toml"))));
        static const QRegularExpression re(QStringLiteral("^\\s*model\\s*=\\s*\"([^\"]+)\""),
                                           QRegularExpression::MultilineOption);
        const QRegularExpressionMatch m = re.match(toml);
        return pickDefaultModel(models, m.hasMatch() ? m.captured(1).trimmed() : QString());
    }
    if (agentId == QLatin1String("agy")) {
        const QString path = QDir::home().filePath(QStringLiteral(".gemini/antigravity-cli/settings.json"));
        const QJsonObject settings = QJsonDocument::fromJson(readFileBytes(path)).object();
        return pickDefaultModel(models, settings.value(QStringLiteral("model")).toString().trimmed());
    }
    if (agentId == QLatin1String("pi")) {
        const QString path = QDir(piAgentDir()).filePath(QStringLiteral("settings.json"));
        const QJsonObject settings = QJsonDocument::fromJson(readFileBytes(path)).object();
        const QString provider = settings.value(QStringLiteral("defaultProvider")).toString().trimmed();
        const QString model = settings.value(QStringLiteral("defaultModel")).toString().trimmed();
        if (!provider.isEmpty() && !model.isEmpty()) {
            return pickDefaultModel(models, provider + QLatin1Char('/') + model);
        }
        return pickDefaultModel(models, model);
    }
    if (agentId == QLatin1String("local")) {
        const QString pinned = readPinnedLocalModel();
        if (!pinned.isEmpty()) {
            for (const QVariant& v : models) {
                if (v.toMap().value(QStringLiteral("id")).toString() == pinned) return pinned;
            }
        }
        for (const QVariant& v : models) {
            const QVariantMap m = v.toMap();
            if (m.value(QStringLiteral("running")).toBool()) return m.value(QStringLiteral("id")).toString();
        }
        const QJsonObject status = QJsonDocument::fromJson(readFileBytes(QDir(localModelsDir()).filePath(QStringLiteral("status.json")))).object();
        return pickDefaultModel(models, status.value(QStringLiteral("last")).toString().trimmed());
    }
    return pickDefaultModel(models, QString());
}

void AgentChatController::discoverAgents() {
    QVariantList list;
    for (const AgentDef& def : kSupportedAgents) {
        if (QStandardPaths::findExecutable(QLatin1String(def.bin)).isEmpty()) {
            continue;
        }
        if (QLatin1String(def.id) == QLatin1String("pi") && !hasPiConfigured()) {
            continue;
        }
        list.append(makeOption(QLatin1String(def.id), QLatin1String(def.label)));
    }

    const bool hasPiBin = !QStandardPaths::findExecutable(QStringLiteral("pi")).isEmpty();
    if (hasPiBin) {
        const QByteArray statusRaw = readFileBytes(QDir(localModelsDir()).filePath(QStringLiteral("status.json")));
        const QByteArray netRaw = readFileBytes(QDir(localModelsDir()).filePath(QStringLiteral("network.json")));
        const QVariantList localModels = parseLocalStatusModels(statusRaw, netRaw);
        if (!localModels.isEmpty()) {
            m_modelCache.insert(QStringLiteral("local"), localModels);
            list.append(makeOption(QStringLiteral("local"), QStringLiteral("Local Model")));
        }
        refreshNetworkModelsAsync();
    }

    m_agents = list;
    emit agentsChanged();

    if (!m_agents.isEmpty() && m_selectedAgent.isEmpty()) {
        m_selectedAgent = m_agents.first().toMap().value(QStringLiteral("id")).toString();
        emit selectedAgentChanged();
        fetchModelsForAgent(m_selectedAgent);
    }

    fetchDefaultAgentAsync();
}

void AgentChatController::fetchDefaultAgentAsync() {
    const QString bin = omarchyBinPath(QStringLiteral("omarchy-default-agent"));
    if (bin.isEmpty()) return;

    auto* proc = new QProcess(this);
    connect(proc, &QProcess::finished, this, [this, proc](int exitCode, QProcess::ExitStatus status) {
        const QString out = (status == QProcess::NormalExit && exitCode == 0)
            ? QString::fromUtf8(proc->readAllStandardOutput()).trimmed()
            : QString();
        proc->deleteLater();
        if (out.isEmpty() || m_userPickedAgent) return;
        for (const QVariant& v : m_agents) {
            if (v.toMap().value(QStringLiteral("id")).toString() == out) {
                if (m_selectedAgent != out) {
                    m_selectedAgent = out;
                    emit selectedAgentChanged();
                    fetchModelsForAgent(m_selectedAgent);
                }
                break;
            }
        }
    });
    connect(proc, &QProcess::errorOccurred, proc, [proc](QProcess::ProcessError) { proc->deleteLater(); });
    proc->start(bin, {});
}

void AgentChatController::refreshNetworkModelsAsync() {
    const QString bin = omarchyBinPath(QStringLiteral("omarchy-models"));
    if (bin.isEmpty()) return;

    auto* proc = new QProcess(this);
    connect(proc, &QProcess::finished, this, [this, proc](int exitCode, QProcess::ExitStatus status) {
        const QByteArray netRaw = (status == QProcess::NormalExit && exitCode == 0)
            ? proc->readAllStandardOutput()
            : readFileBytes(QDir(localModelsDir()).filePath(QStringLiteral("network.json")));
        proc->deleteLater();

        const QByteArray statusRaw = readFileBytes(QDir(localModelsDir()).filePath(QStringLiteral("status.json")));
        const QVariantList localModels = parseLocalStatusModels(statusRaw, netRaw);
        if (localModels.isEmpty()) return;

        m_modelCache.insert(QStringLiteral("local"), localModels);
        bool hasLocalEntry = false;
        for (const QVariant& v : m_agents) {
            if (v.toMap().value(QStringLiteral("id")).toString() == QLatin1String("local")) {
                hasLocalEntry = true;
                break;
            }
        }
        if (!hasLocalEntry) {
            m_agents.append(makeOption(QStringLiteral("local"), QStringLiteral("Local Model")));
            emit agentsChanged();
        }
        if (m_selectedAgent == QLatin1String("local")) {
            applyFetchedModels(QStringLiteral("local"), localModels,
                               readDefaultModelFromDisk(QStringLiteral("local"), QString(), localModels));
        }
    });
    connect(proc, &QProcess::errorOccurred, proc, [proc](QProcess::ProcessError) { proc->deleteLater(); });
    proc->start(bin, {QStringLiteral("network"), QStringLiteral("--json")});
}

void AgentChatController::fetchAccountHomeAsync(const QString& agentId, std::function<void(const QString&)> cb) {
    if (m_accountHomes.contains(agentId)) {
        cb(m_accountHomes.value(agentId));
        return;
    }
    const QString bin = omarchyBinPath(QStringLiteral("omarchy-agent-account-home"));
    if (bin.isEmpty()) {
        m_accountHomes.insert(agentId, QString());
        cb(QString());
        return;
    }
    auto* proc = new QProcess(this);
    connect(proc, &QProcess::finished, this, [this, proc, agentId, cb](int exitCode, QProcess::ExitStatus status) {
        const QString home = (status == QProcess::NormalExit && exitCode == 0)
            ? QString::fromUtf8(proc->readAllStandardOutput()).trimmed()
            : QString();
        proc->deleteLater();
        m_accountHomes.insert(agentId, home);
        cb(home);
    });
    connect(proc, &QProcess::errorOccurred, this, [this, proc, agentId, cb](QProcess::ProcessError) {
        proc->deleteLater();
        m_accountHomes.insert(agentId, QString());
        cb(QString());
    });
    proc->start(bin, {agentId});
}

void AgentChatController::applyFetchedModels(const QString& agentId,
                                             const QVariantList& list,
                                             const QString& preferredDefault) {
    if (!list.isEmpty()) {
        m_modelCache.insert(agentId, list);
    }
    if (agentId != m_selectedAgent) return;

    if (m_models != list) {
        m_models = list;
        emit modelsChanged();
    }

    const QString remembered = m_selectedModelByAgent.value(agentId);
    const QString nextModel = !remembered.isEmpty()
        ? pickDefaultModel(list, remembered)
        : (preferredDefault.isEmpty() ? pickDefaultModel(list, QString()) : preferredDefault);
    if (m_selectedModel != nextModel) {
        m_selectedModel = nextModel;
        if (!nextModel.isEmpty()) {
            m_selectedModelByAgent.insert(agentId, nextModel);
        }
        emit selectedModelChanged();
    }
}

void AgentChatController::fetchModelsForAgent(const QString& agentId) {
    if (agentId.isEmpty()) {
        applyFetchedModels(agentId, {}, {});
        return;
    }

    if (m_modelCache.contains(agentId) && agentId != QLatin1String("local")) {
        const QVariantList cached = m_modelCache.value(agentId);
        applyFetchedModels(agentId, cached,
                           readDefaultModelFromDisk(agentId, m_accountHomes.value(agentId), cached));
        return;
    }

    if (agentId == QLatin1String("claude")) {
        const QVariantList list = {
            makeOption(QStringLiteral("fable"), QStringLiteral("Fable")),
            makeOption(QStringLiteral("opus"), QStringLiteral("Opus")),
            makeOption(QStringLiteral("sonnet"), QStringLiteral("Sonnet")),
            makeOption(QStringLiteral("haiku"), QStringLiteral("Haiku")),
        };
        m_modelCache.insert(agentId, list);
        applyFetchedModels(agentId, list, readDefaultModelFromDisk(agentId, m_accountHomes.value(agentId), list));
        fetchAccountHomeAsync(agentId, [this, agentId, list](const QString& home) {
            if (!home.isEmpty() && !m_selectedModelByAgent.contains(agentId)) {
                applyFetchedModels(agentId, list, readDefaultModelFromDisk(agentId, home, list));
            }
        });
        return;
    }

    if (agentId == QLatin1String("codex")) {
        fetchAccountHomeAsync(agentId, [this, agentId](const QString& home) {
            const QString dir = home.isEmpty() ? QDir::home().filePath(QStringLiteral(".codex")) : home;
            const QVariantList list = parseCodexModelsJson(readFileBytes(QDir(dir).filePath(QStringLiteral("models_cache.json"))));
            applyFetchedModels(agentId, list, readDefaultModelFromDisk(agentId, home, list));
        });
        return;
    }

    if (agentId == QLatin1String("local")) {
        const QByteArray statusRaw = readFileBytes(QDir(localModelsDir()).filePath(QStringLiteral("status.json")));
        const QByteArray netRaw = readFileBytes(QDir(localModelsDir()).filePath(QStringLiteral("network.json")));
        const QVariantList list = parseLocalStatusModels(statusRaw, netRaw);
        applyFetchedModels(agentId, list, readDefaultModelFromDisk(agentId, QString(), list));
        refreshNetworkModelsAsync();
        return;
    }

    // Clear stale models while fetching async CLI models
    if (!m_models.isEmpty()) {
        m_models.clear();
        emit modelsChanged();
    }
    if (!m_selectedModel.isEmpty()) {
        m_selectedModel.clear();
        emit selectedModelChanged();
    }

    QString bin;
    QStringList args;
    if (agentId == QLatin1String("agy")) {
        bin = QStringLiteral("agy");
        args << QStringLiteral("models");
    } else if (agentId == QLatin1String("opencode")) {
        bin = QStringLiteral("opencode");
        args << QStringLiteral("models");
    } else if (agentId == QLatin1String("pi")) {
        if (!hasPiConfigured()) return;
        bin = QStringLiteral("pi");
        args << QStringLiteral("--list-models");
    } else {
        return;
    }

    auto* proc = new QProcess(this);
    connect(proc, &QProcess::finished, this, [this, proc, agentId](int exitCode, QProcess::ExitStatus status) {
        const QString out = (status == QProcess::NormalExit && exitCode == 0)
            ? QString::fromUtf8(proc->readAllStandardOutput())
            : QString();
        proc->deleteLater();

        QVariantList list;
        if (agentId == QLatin1String("agy")) {
            list = parseAgyModelsOutput(out);
        } else if (agentId == QLatin1String("opencode")) {
            list = parseOpencodeModelsOutput(out);
        } else if (agentId == QLatin1String("pi")) {
            list = parsePiModelsOutput(out);
        }
        applyFetchedModels(agentId, list, readDefaultModelFromDisk(agentId, QString(), list));
    });
    connect(proc, &QProcess::errorOccurred, proc, [proc](QProcess::ProcessError) { proc->deleteLater(); });
    proc->start(bin, args);
}

QString AgentChatController::vmKeyFor(const QVariantMap& vmMap, const QVariantMap& hostMap) {
    const QString vmName = vmMap.value(QStringLiteral("name")).toString().trimmed();
    if (vmName.isEmpty()) return {};
    const QString hostId = hostMap.value(QStringLiteral("id"), QStringLiteral("local")).toString().trimmed();
    return hostId + QLatin1Char(':') + vmName;
}

QVariantList AgentChatController::messages() const {
    if (m_activeVmKey.isEmpty()) return {};
    auto it = m_sessions.constFind(m_activeVmKey);
    return it == m_sessions.constEnd() ? QVariantList{} : it->messages;
}

QString AgentChatController::statusText() const {
    if (m_busy && !m_activeRunVmKey.isEmpty() && m_activeRunVmKey != m_activeVmKey) {
        return QString();
    }
    return m_statusText;
}

void AgentChatController::setActiveVm(const QVariantMap& vmMap, const QVariantMap& hostMap) {
    const QString nextKey = vmKeyFor(vmMap, hostMap);
    const QString prevName = activeVmName();
    m_activeVm = vmMap;
    m_activeHost = hostMap;
    if (nextKey != m_activeVmKey) {
        m_activeVmKey = nextKey;
        emit messagesChanged();
        emit statusTextChanged();
        emit activeVmChanged();
    } else if (activeVmName() != prevName) {
        emit activeVmChanged();
    }
}

void AgentChatController::selectAgent(const QString& id) {
    const QString clean = id.trimmed();
    if (clean.isEmpty() || clean == m_selectedAgent) return;
    m_userPickedAgent = true;
    m_selectedAgent = clean;
    emit selectedAgentChanged();
    fetchModelsForAgent(m_selectedAgent);
}

void AgentChatController::selectModel(const QString& id) {
    const QString clean = id.trimmed();
    if (clean == m_selectedModel) return;
    m_selectedModel = clean;
    if (!m_selectedAgent.isEmpty()) {
        m_selectedModelByAgent.insert(m_selectedAgent, clean);
    }
    emit selectedModelChanged();
}

void AgentChatController::clearSession() {
    if (m_activeVmKey.isEmpty()) return;
    if (m_busy && m_activeRunVmKey == m_activeVmKey) {
        stop();
    }
    m_sessions.remove(m_activeVmKey);
    if (!m_busy || m_activeRunVmKey == m_activeVmKey) {
        setStatusText(QString());
    }
    emit messagesChanged();
}

void AgentChatController::clearSessionForVm(const QString& vmName) {
    const QString clean = vmName.trimmed();
    if (clean.isEmpty()) return;
    QVariantMap vm;
    vm.insert(QStringLiteral("name"), clean);
    const QString key = vmKeyFor(vm, m_activeHost);
    if (key.isEmpty()) return;
    if (m_busy && m_activeRunVmKey == key) {
        stop();
    }
    const bool removed = m_sessions.remove(key) > 0;
    if (key == m_activeVmKey && removed) {
        setStatusText(QString());
        emit messagesChanged();
    }
}

void AgentChatController::setStatusText(const QString& status) {
    if (m_statusText == status) return;
    m_statusText = status;
    emit statusTextChanged();
}

void AgentChatController::setBusy(bool busy) {
    if (m_busy == busy) return;
    m_busy = busy;
    emit busyChanged();
}

void AgentChatController::cleanupTempMcpConfig() {
    if (!m_tempMcpConfigPath.isEmpty()) {
        QFile::remove(m_tempMcpConfigPath);
        m_tempMcpConfigPath.clear();
    }
}

AgentCommandSpec AgentChatController::buildCommand(const QString& agentId,
                                                   const QString& userPrompt,
                                                   const QString& sessionId,
                                                   const QString& model,
                                                   const QVariantMap& vmMap,
                                                   const QVariantMap& hostMap,
                                                   const QString& mcpConfigPath,
                                                   const QString& accountHome,
                                                   const QStringList& localOverlay) {
    AgentCommandSpec spec;
    const QString safeModel = isValidModelId(model) ? model : QString();
    const QString vmName = vmMap.value(QStringLiteral("name")).toString().trimmed();

    if (agentId == QLatin1String("claude")) {
        spec.program = QStringLiteral("claude");
        spec.format = QStringLiteral("claude");
        if (!accountHome.isEmpty()) {
            spec.extraEnv.insert(QStringLiteral("CLAUDE_CONFIG_DIR"), accountHome);
        }

        const McpServerCommand mcp = omamoxMcpCommand(vmName, hostMap);
        QJsonArray argsArr;
        for (const QString& a : mcp.args) argsArr.append(a);
        QJsonObject omamoxServer;
        omamoxServer.insert(QStringLiteral("command"), mcp.program);
        omamoxServer.insert(QStringLiteral("args"), argsArr);
        QJsonObject servers;
        servers.insert(QStringLiteral("omamox"), omamoxServer);
        QJsonObject root;
        root.insert(QStringLiteral("mcpServers"), servers);
        spec.mcpConfigJson = QString::fromUtf8(QJsonDocument(root).toJson(QJsonDocument::Compact));

        spec.args << QStringLiteral("--permission-mode") << QStringLiteral("auto")
                  << QStringLiteral("--print")
                  << QStringLiteral("--output-format") << QStringLiteral("stream-json")
                  << QStringLiteral("--verbose")
                  << QStringLiteral("--include-partial-messages");
        if (!mcpConfigPath.isEmpty()) {
            spec.args << QStringLiteral("--mcp-config") << mcpConfigPath;
        }
        if (!safeModel.isEmpty()) {
            spec.args << QStringLiteral("--model") << safeModel;
        }
        if (!sessionId.isEmpty()) {
            spec.args << QStringLiteral("--resume") << sessionId;
        }
        spec.args << QStringLiteral("--append-system-prompt")
                  << buildVmContextPrompt(vmMap, hostMap, /*hasMcp=*/true);
        spec.args << QStringLiteral("--") << userPrompt;
        return spec;
    }

    if (agentId == QLatin1String("codex")) {
        spec.program = QStringLiteral("codex");
        spec.format = QStringLiteral("codex");
        if (!accountHome.isEmpty()) {
            spec.extraEnv.insert(QStringLiteral("CODEX_HOME"), accountHome);
        }

        const McpServerCommand mcp = omamoxMcpCommand(vmName, hostMap);
        spec.args << QStringLiteral("exec")
                  << QStringLiteral("--dangerously-bypass-approvals-and-sandbox")
                  << QStringLiteral("--skip-git-repo-check")
                  << QStringLiteral("--json")
                  << QStringLiteral("-c") << QStringLiteral("mcp_servers.omamox.command=%1").arg(tomlEscapeString(mcp.program))
                  << QStringLiteral("-c") << QStringLiteral("mcp_servers.omamox.args=%1").arg(tomlStringArray(mcp.args));
        if (!safeModel.isEmpty()) {
            spec.args << QStringLiteral("--model") << safeModel;
        }
        if (!sessionId.isEmpty()) {
            spec.args << QStringLiteral("resume") << sessionId;
        }
        const QString prompt = sessionId.isEmpty()
            ? buildVmContextPrompt(vmMap, hostMap, /*hasMcp=*/true) + QStringLiteral("\n\nUser request:\n") + userPrompt
            : userPrompt;
        spec.args << QStringLiteral("--") << prompt;
        return spec;
    }

    const QString cliPrompt = sessionId.isEmpty()
        ? buildVmContextPrompt(vmMap, hostMap, /*hasMcp=*/false) + QStringLiteral("\n\nUser request:\n") + userPrompt
        : userPrompt;

    if (agentId == QLatin1String("agy")) {
        spec.program = QStringLiteral("agy");
        spec.format = QStringLiteral("agy");
        spec.args << QStringLiteral("--dangerously-skip-permissions")
                  << QStringLiteral("--print") << cliPrompt
                  << QStringLiteral("--output-format") << QStringLiteral("stream-json");
        if (!safeModel.isEmpty()) {
            spec.args << QStringLiteral("--model") << safeModel;
        }
        if (!sessionId.isEmpty()) {
            spec.args << QStringLiteral("--conversation") << sessionId;
        }
        return spec;
    }

    if (agentId == QLatin1String("opencode")) {
        spec.program = QStringLiteral("opencode");
        spec.format = QStringLiteral("opencode");
        spec.args << QStringLiteral("run") << QStringLiteral("--format") << QStringLiteral("json");
        if (!safeModel.isEmpty()) {
            spec.args << QStringLiteral("--model") << safeModel;
        }
        if (!sessionId.isEmpty()) {
            spec.args << QStringLiteral("--session") << sessionId;
        }
        spec.args << cliPrompt;
        return spec;
    }

    if (agentId == QLatin1String("pi") || agentId == QLatin1String("local")) {
        spec.program = QStringLiteral("pi");
        spec.format = QStringLiteral("pi");
        spec.args << QStringLiteral("--print") << QStringLiteral("--mode") << QStringLiteral("json");
        if (!sessionId.isEmpty()) {
            spec.args << QStringLiteral("--session") << sessionId;
        }
        if (agentId == QLatin1String("local")) {
            if (localOverlay.size() != 3) {
                spec.error = QStringLiteral("Local model overlay is unavailable");
                return spec;
            }
            spec.args << QStringLiteral("--extension") << localOverlay[0]
                      << QStringLiteral("--provider") << localOverlay[1]
                      << QStringLiteral("--model") << localOverlay[2];
        } else if (!safeModel.isEmpty()) {
            spec.args << QStringLiteral("--model") << safeModel;
        }
        spec.args << cliPrompt;
        return spec;
    }

    spec.error = QStringLiteral("Unsupported agent: %1").arg(agentId);
    return spec;
}

void AgentChatController::sendMessage(const QString& text) {
    const QString prompt = text.trimmed();
    if (prompt.isEmpty() || m_busy || m_activeVmKey.isEmpty()) {
        return;
    }
    if (m_selectedAgent.isEmpty()) {
        VmChatSession& session = m_sessions[m_activeVmKey];
        QVariantMap err;
        err.insert(QStringLiteral("id"), m_nextMessageId++);
        err.insert(QStringLiteral("role"), QStringLiteral("error"));
        err.insert(QStringLiteral("text"), QStringLiteral("No coding agent found. Install Claude Code, Codex, Antigravity, OpenCode, or Pi."));
        err.insert(QStringLiteral("thinking"), QString());
        err.insert(QStringLiteral("activities"), QVariantList{});
        err.insert(QStringLiteral("streaming"), false);
        session.messages.append(err);
        emit messagesChanged();
        return;
    }

    VmChatSession& session = m_sessions[m_activeVmKey];
    if (session.sessionAgent != m_selectedAgent) {
        session.sessionId.clear();
        session.sessionAgent = m_selectedAgent;
    }

    QVariantMap userMsg;
    userMsg.insert(QStringLiteral("id"), m_nextMessageId++);
    userMsg.insert(QStringLiteral("role"), QStringLiteral("user"));
    userMsg.insert(QStringLiteral("text"), prompt);
    userMsg.insert(QStringLiteral("thinking"), QString());
    userMsg.insert(QStringLiteral("activities"), QVariantList{});
    userMsg.insert(QStringLiteral("streaming"), false);
    session.messages.append(userMsg);

    QVariantMap assistantMsg;
    assistantMsg.insert(QStringLiteral("id"), m_nextMessageId++);
    assistantMsg.insert(QStringLiteral("role"), QStringLiteral("assistant"));
    assistantMsg.insert(QStringLiteral("text"), QString());
    assistantMsg.insert(QStringLiteral("thinking"), QString());
    assistantMsg.insert(QStringLiteral("activities"), QVariantList{});
    assistantMsg.insert(QStringLiteral("streaming"), true);
    session.messages.append(assistantMsg);

    m_activeRunVmKey = m_activeVmKey;
    m_activeRunVmName = activeVmName();
    m_activeAssistantIndex = session.messages.size() - 1;
    m_streamState = StreamParseState{};
    m_streamState.sessionId = session.sessionId;
    m_stdoutBuf.clear();
    m_stderrBuf.clear();
    m_stopping = false;
    ++m_runGeneration;

    setBusy(true);
    setStatusText(QStringLiteral("Starting…"));
    emit messagesChanged();

    const QString vmKey = m_activeRunVmKey;
    const QString agentId = m_selectedAgent;
    const QString model = m_selectedModel;
    const QString sessionId = session.sessionId;
    const QVariantMap vmMap = m_activeVm;
    const QVariantMap hostMap = m_activeHost;
    const quint64 gen = m_runGeneration;

    if (agentId == QLatin1String("local")) {
        const QString bin = omarchyBinPath(QStringLiteral("omarchy-models"));
        if (bin.isEmpty()) {
            finishActiveRun(true, QStringLiteral("omarchy-models command not found"));
            return;
        }
        auto* overlayProc = new QProcess(this);
        QStringList args{QStringLiteral("overlay"), QStringLiteral("pi")};
        if (isValidModelId(model)) args << model;
        connect(overlayProc, &QProcess::finished, this,
                [this, overlayProc, gen, vmKey, agentId, prompt, sessionId, model, vmMap, hostMap](int exitCode, QProcess::ExitStatus status) {
            const QString out = (status == QProcess::NormalExit && exitCode == 0)
                ? QString::fromUtf8(overlayProc->readAllStandardOutput()).trimmed()
                : QString();
            overlayProc->deleteLater();
            if (gen != m_runGeneration || !m_busy) return;
            const QStringList overlay = out.isEmpty() ? QStringList{} : out.split(QLatin1Char('\n'));
            if (overlay.size() != 3) {
                finishActiveRun(true, QStringLiteral("Could not resolve local model overlay"));
                return;
            }
            launchPreparedTurn(vmKey, agentId, prompt, sessionId, model, vmMap, hostMap, overlay);
        });
        connect(overlayProc, &QProcess::errorOccurred, this, [this, overlayProc, gen](QProcess::ProcessError) {
            overlayProc->deleteLater();
            if (gen != m_runGeneration || !m_busy) return;
            finishActiveRun(true, QStringLiteral("Failed to run omarchy-models overlay"));
        });
        overlayProc->start(bin, args);
        return;
    }

    if (agentId == QLatin1String("claude") || agentId == QLatin1String("codex")) {
        fetchAccountHomeAsync(agentId, [this, gen, vmKey, agentId, prompt, sessionId, model, vmMap, hostMap](const QString&) {
            if (gen != m_runGeneration || !m_busy) return;
            launchPreparedTurn(vmKey, agentId, prompt, sessionId, model, vmMap, hostMap);
        });
        return;
    }

    launchPreparedTurn(vmKey, agentId, prompt, sessionId, model, vmMap, hostMap);
}

void AgentChatController::launchPreparedTurn(const QString& vmKey,
                                             const QString& agentId,
                                             const QString& userPrompt,
                                             const QString& sessionId,
                                             const QString& model,
                                             const QVariantMap& vmMap,
                                             const QVariantMap& hostMap,
                                             const QStringList& localOverlay) {
    cleanupTempMcpConfig();

    AgentCommandSpec spec = buildCommand(
        agentId,
        userPrompt,
        sessionId,
        model,
        vmMap,
        hostMap,
        QString(),
        m_accountHomes.value(agentId),
        localOverlay);

    if (!spec.error.isEmpty()) {
        finishActiveRun(true, spec.error);
        return;
    }

    if (!spec.mcpConfigJson.isEmpty()) {
        QTemporaryFile tf(QDir::temp().filePath(QStringLiteral("omamox-mcp-XXXXXX.json")));
        tf.setAutoRemove(false);
        if (!tf.open()) {
            finishActiveRun(true, QStringLiteral("Failed to create temporary MCP config"));
            return;
        }
        tf.setPermissions(QFileDevice::ReadOwner | QFileDevice::WriteOwner);
        tf.write(spec.mcpConfigJson.toUtf8());
        tf.close();
        m_tempMcpConfigPath = tf.fileName();
        const int sepIdx = spec.args.indexOf(QStringLiteral("--"));
        const int insertAt = sepIdx >= 0 ? sepIdx : spec.args.size();
        spec.args.insert(insertAt, m_tempMcpConfigPath);
        spec.args.insert(insertAt, QStringLiteral("--mcp-config"));
    }

    m_activeRunFormat = spec.format;
    m_activeRunVmKey = vmKey;

    auto* proc = new QProcess(this);
    m_process = proc;
    QProcessEnvironment env = QProcessEnvironment::systemEnvironment();
    for (auto it = spec.extraEnv.constBegin(); it != spec.extraEnv.constEnd(); ++it) {
        env.insert(it.key(), it.value());
    }
    proc->setProcessEnvironment(env);

    connect(proc, &QProcess::readyReadStandardOutput, this, &AgentChatController::handleProcessOutput);
    connect(proc, &QProcess::readyReadStandardError, this, [this, proc]() {
        if (proc != m_process) return;
        m_stderrBuf += QString::fromUtf8(proc->readAllStandardError());
        if (m_stderrBuf.size() > 8192) {
            m_stderrBuf = m_stderrBuf.right(8192);
        }
    });
    connect(proc, &QProcess::finished, this, &AgentChatController::handleProcessFinished);
    connect(proc, &QProcess::errorOccurred, this, [this, proc](QProcess::ProcessError err) {
        if (proc != m_process) return;
        if (err == QProcess::FailedToStart) {
            const QString msg = QStringLiteral("Failed to launch %1: %2").arg(proc->program(), proc->errorString());
            m_process = nullptr;
            proc->deleteLater();
            finishActiveRun(true, msg);
        }
    });

    setStatusText(QStringLiteral("Thinking…"));
    proc->start(spec.program, spec.args);
    proc->closeWriteChannel();
}

void AgentChatController::stop() {
    ++m_runGeneration;
    m_stopping = true;
    if (m_process && m_process->state() != QProcess::NotRunning) {
        setStatusText(QStringLiteral("Stopping…"));
        QProcess* proc = m_process;
        proc->terminate();
        QTimer::singleShot(1500, proc, [proc]() {
            if (proc->state() != QProcess::NotRunning) {
                proc->kill();
            }
        });
    } else if (m_busy) {
        finishActiveRun(false, QString());
    }
}

void AgentChatController::handleProcessOutput() {
    if (!m_process) return;
    m_stdoutBuf += m_process->readAllStandardOutput();

    bool changed = false;
    while (true) {
        const int nl = m_stdoutBuf.indexOf('\n');
        if (nl < 0) break;
        QByteArray rawLine = m_stdoutBuf.left(nl);
        m_stdoutBuf.remove(0, nl + 1);
        if (rawLine.endsWith('\r')) rawLine.chop(1);
        const QString line = QString::fromUtf8(rawLine);
        if (line.trimmed().isEmpty()) continue;
        parseNdjsonLine(m_activeRunFormat, line, m_streamState);
        changed = true;
    }

    if (changed) {
        syncStreamStateToMessage();
    }
}

void AgentChatController::handleProcessFinished(int exitCode, QProcess::ExitStatus exitStatus) {
    QProcess* proc = qobject_cast<QProcess*>(sender());
    if (proc) {
        if (proc == m_process) {
            m_stdoutBuf += proc->readAllStandardOutput();
            m_stderrBuf += QString::fromUtf8(proc->readAllStandardError());
            m_process = nullptr;
        }
        proc->deleteLater();
    }

    const QString tail = QString::fromUtf8(m_stdoutBuf).trimmed();
    m_stdoutBuf.clear();
    if (!tail.isEmpty()) {
        for (const QString& line : tail.split(QLatin1Char('\n'))) {
            if (!line.trimmed().isEmpty()) {
                parseNdjsonLine(m_activeRunFormat, line, m_streamState);
            }
        }
    }

    const bool failed = !m_stopping && (exitStatus != QProcess::NormalExit || exitCode != 0);
    QString errMsg;
    if (failed) {
        const QString errTail = m_stderrBuf.trimmed();
        errMsg = errTail.isEmpty()
            ? QStringLiteral("Agent exited with status %1").arg(exitCode)
            : errTail.right(600);
    }
    finishActiveRun(failed, errMsg);
}

void AgentChatController::syncStreamStateToMessage() {
    auto it = m_sessions.find(m_activeRunVmKey);
    if (it == m_sessions.end()) return;
    if (m_activeAssistantIndex < 0 || m_activeAssistantIndex >= it->messages.size()) return;

    if (!m_streamState.sessionId.isEmpty()) {
        it->sessionId = m_streamState.sessionId;
    }

    QVariantMap msg = it->messages[m_activeAssistantIndex].toMap();
    msg.insert(QStringLiteral("text"), m_streamState.text);
    msg.insert(QStringLiteral("thinking"), m_streamState.thinking);
    msg.insert(QStringLiteral("activities"), activitiesToVariant(m_streamState.activities));
    msg.insert(QStringLiteral("streaming"), m_busy);
    it->messages[m_activeAssistantIndex] = msg;

    if (!m_streamState.statusText.isEmpty()) {
        setStatusText(m_streamState.statusText);
    }
    if (m_activeRunVmKey == m_activeVmKey) {
        emit messagesChanged();
    }
}

void AgentChatController::finishActiveRun(bool failed, const QString& errorMessage) {
    cleanupTempMcpConfig();
    const bool cancelled = m_stopping && !failed;
    finishRunningActivities(m_streamState, (failed || cancelled) ? QStringLiteral("error") : QStringLiteral("done"));
    m_activeRunVmName.clear();
    setBusy(false);

    auto it = m_sessions.find(m_activeRunVmKey);
    if (it != m_sessions.end() && m_activeAssistantIndex >= 0 && m_activeAssistantIndex < it->messages.size()) {
        if (!m_streamState.sessionId.isEmpty()) {
            it->sessionId = m_streamState.sessionId;
        }
        QVariantMap msg = it->messages[m_activeAssistantIndex].toMap();
        msg.insert(QStringLiteral("text"), m_streamState.text);
        msg.insert(QStringLiteral("thinking"), m_streamState.thinking);
        msg.insert(QStringLiteral("activities"), activitiesToVariant(m_streamState.activities));
        msg.insert(QStringLiteral("streaming"), false);

        if (cancelled && m_streamState.text.trimmed().isEmpty() &&
            m_streamState.thinking.trimmed().isEmpty() && m_streamState.activities.isEmpty()) {
            it->messages.removeAt(m_activeAssistantIndex);
        } else if (failed && m_streamState.text.trimmed().isEmpty() && m_streamState.activities.isEmpty()) {
            msg.insert(QStringLiteral("role"), QStringLiteral("error"));
            msg.insert(QStringLiteral("text"), errorMessage.isEmpty() ? QStringLiteral("Agent request failed") : errorMessage);
            it->messages[m_activeAssistantIndex] = msg;
        } else {
            it->messages[m_activeAssistantIndex] = msg;
            if (failed && !errorMessage.isEmpty()) {
                QVariantMap err;
                err.insert(QStringLiteral("id"), m_nextMessageId++);
                err.insert(QStringLiteral("role"), QStringLiteral("error"));
                err.insert(QStringLiteral("text"), errorMessage);
                err.insert(QStringLiteral("thinking"), QString());
                err.insert(QStringLiteral("activities"), QVariantList{});
                err.insert(QStringLiteral("streaming"), false);
                it->messages.append(err);
            }
        }
        if (m_activeRunVmKey == m_activeVmKey) {
            emit messagesChanged();
        }
    }

    setStatusText(QString());
    m_activeRunVmKey.clear();
    m_activeAssistantIndex = -1;
    m_stopping = false;
}

QString AgentChatController::formatToolStatus(const QString& name, const QJsonObject& input) {
    const QString stripped = stripMcpPrefix(name.trimmed());
    const QString tool = stripped.toLower();

    // Omamox MCP tools
    if (tool == QLatin1String("vm_exec")) return QStringLiteral("Running vm_exec");
    if (tool == QLatin1String("vm_screenshot")) return QStringLiteral("Capturing screenshot");
    if (tool == QLatin1String("vm_mouse")) {
        const QString action = input.value(QStringLiteral("action")).toString().toLower();
        if (action == QLatin1String("scroll")) return QStringLiteral("Scrolling screen");
        if (action == QLatin1String("drag")) return QStringLiteral("Dragging screen");
        if (action == QLatin1String("move")) return QStringLiteral("Moving pointer");
        return QStringLiteral("Clicking screen");
    }
    if (tool == QLatin1String("vm_type")) return QStringLiteral("Typing in VM");
    if (tool == QLatin1String("vm_send_keys")) return QStringLiteral("Sending keys");
    if (tool == QLatin1String("vm_wait")) return QStringLiteral("Waiting for VM");
    if (tool == QLatin1String("vm_logs")) return QStringLiteral("Reading VM logs");
    if (tool == QLatin1String("vm_file_read")) return QStringLiteral("Reading VM file");
    if (tool == QLatin1String("vm_file_write")) return QStringLiteral("Writing VM file");
    if (tool == QLatin1String("vm_snapshot_create")) return QStringLiteral("Creating snapshot");
    if (tool == QLatin1String("vm_snapshot_restore")) return QStringLiteral("Restoring snapshot");
    if (tool == QLatin1String("vm_record_start")) return QStringLiteral("Starting recording");
    if (tool == QLatin1String("vm_record_stop")) return QStringLiteral("Stopping recording");
    if (tool == QLatin1String("vm_record_status")) return QStringLiteral("Checking recording");
    if (tool == QLatin1String("vm_fleet_exec")) return QStringLiteral("Running fleet exec");
    if (tool == QLatin1String("vm_list")) return QStringLiteral("Listing VMs");
    if (tool == QLatin1String("vm_use")) return QStringLiteral("Selecting VM");
    if (tool == QLatin1String("vm_start")) return QStringLiteral("Starting VM");
    if (tool == QLatin1String("vm_stop")) return QStringLiteral("Stopping VM");
    if (tool == QLatin1String("vm_create")) return QStringLiteral("Creating VM");
    if (tool == QLatin1String("vm_delete")) return QStringLiteral("Deleting VM");
    if (tool == QLatin1String("vm_template_save")) return QStringLiteral("Saving template");

    // Standard coding agent tools (aligned with Omarchy Studio agents.mjs)
    auto pickStr = [&input](std::initializer_list<const char*> keys) -> QString {
        for (const char* k : keys) {
            const QString v = input.value(QLatin1String(k)).toString().trimmed();
            if (!v.isEmpty()) return v;
        }
        return {};
    };

    const QString filePath = pickStr({"file_path", "path", "target_file", "Path", "TargetFile", "AbsolutePath", "file"});
    const QString base = filePath.isEmpty() ? QString() : QFileInfo(filePath).fileName();

    if (tool.contains(QStringLiteral("read")) || tool.contains(QStringLiteral("view"))) {
        return base.isEmpty() ? QStringLiteral("Reading files") : QStringLiteral("Reading %1").arg(base);
    }
    if (tool.contains(QStringLiteral("write")) || tool.contains(QStringLiteral("create"))) {
        return base.isEmpty() ? QStringLiteral("Writing file") : QStringLiteral("Writing %1").arg(base);
    }
    static const QRegularExpression sedPatchRe(QStringLiteral("(^|[^a-z])(sed|patch)($|[^a-z])"));
    if (tool.contains(QStringLiteral("edit")) || tool.contains(QStringLiteral("replace")) || sedPatchRe.match(tool).hasMatch()) {
        return base.isEmpty() ? QStringLiteral("Editing code") : QStringLiteral("Editing %1").arg(base);
    }

    static const QRegularExpression execWordRe(QStringLiteral("(^|[^a-z])exec($|[^a-z])"));
    if (tool.contains(QStringLiteral("bash")) || tool.contains(QStringLiteral("command")) ||
        tool.contains(QStringLiteral("shell")) || execWordRe.match(tool).hasMatch()) {
        const QString cmd = pickStr({"command", "cmd", "CommandLine"});
        const QString summary = pickStr({"toolSummary", "description"}).simplified();
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral(" exec"))) return QStringLiteral("Running vm_exec");
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral("screenshot"))) return QStringLiteral("Capturing screenshot");
        if (cmd.contains(QStringLiteral("omamox")) && (cmd.contains(QStringLiteral(" click")) || cmd.contains(QStringLiteral(" mouse")))) return QStringLiteral("Clicking screen");
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral(" type"))) return QStringLiteral("Typing in VM");
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral("send-key"))) return QStringLiteral("Sending keys");
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral(" wait"))) return QStringLiteral("Waiting for VM");
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral(" snap"))) return QStringLiteral("Managing snapshot");
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral(" record"))) return QStringLiteral("Recording screen");
        if (cmd.contains(QStringLiteral("omamox")) && cmd.contains(QStringLiteral(" logs"))) return QStringLiteral("Reading VM logs");
        if (!summary.isEmpty()) return summary.left(48);
        return QStringLiteral("Running command");
    }

    static const QRegularExpression listWordRe(QStringLiteral("(^|[^a-z])list($|[^a-z])"));
    if (tool.contains(QStringLiteral("grep")) || tool.contains(QStringLiteral("glob")) ||
        tool.contains(QStringLiteral("find")) || tool.contains(QStringLiteral("search")) || listWordRe.match(tool).hasMatch()) {
        return base.isEmpty() ? QStringLiteral("Inspecting workspace") : QStringLiteral("Inspecting %1").arg(base);
    }
    if (tool == QLatin1String("skill")) {
        const QString sk = input.value(QStringLiteral("skill")).toString().trimmed();
        return sk.isEmpty() ? QStringLiteral("Loading skill") : QStringLiteral("Loading %1").arg(sk.left(32));
    }
    return stripped.isEmpty() ? QString() : QStringLiteral("Running %1").arg(stripped.left(28));
}

QJsonObject AgentChatController::extractPartialToolInput(const QString& raw) {
    static const QRegularExpression re(
        QStringLiteral("\"(file_path|path|Path|target_file|TargetFile|AbsolutePath|command|cmd|CommandLine|description|toolSummary|action)\"\\s*:\\s*\"((?:[^\"\\\\]|\\\\.)*)\""));
    QJsonObject out;
    auto it = re.globalMatch(raw);
    while (it.hasNext()) {
        const QRegularExpressionMatch m = it.next();
        const QString key = m.captured(1);
        if (out.contains(key)) continue;
        const QString escaped = QLatin1Char('"') + m.captured(2) + QLatin1Char('"');
        const QJsonDocument d = QJsonDocument::fromJson((QLatin1Char('[') + escaped + QLatin1Char(']')).toUtf8());
        if (d.isArray() && !d.array().isEmpty()) {
            out.insert(key, d.array().first().toString());
        } else {
            out.insert(key, m.captured(2));
        }
    }
    return out;
}

void AgentChatController::parseNdjsonLine(const QString& format, const QString& line, StreamParseState& state) {
    QJsonParseError err{};
    const QJsonDocument doc = QJsonDocument::fromJson(line.toUtf8(), &err);
    if (err.error != QJsonParseError::NoError || !doc.isObject()) {
        if (!line.trimmed().isEmpty()) {
            emitDeltaText(state, line + QLatin1Char('\n'));
        }
        return;
    }

    const QJsonObject obj = doc.object();

    if (format == QLatin1String("agy")) {
        const QString cid = obj.value(QStringLiteral("conversation_id")).toString();
        if (!cid.isEmpty()) state.sessionId = cid;

        const QString ev = obj.value(QStringLiteral("event")).toString();
        if (ev == QLatin1String("step_update") && obj.value(QStringLiteral("step_update")).isObject()) {
            const QJsonObject s = obj.value(QStringLiteral("step_update")).toObject();
            const QString scid = s.value(QStringLiteral("conversation_id")).toString();
            if (!scid.isEmpty()) state.sessionId = scid;

            const QString stepType = s.value(QStringLiteral("step_type")).toString();
            QString thought = s.value(QStringLiteral("thought_delta")).toString();
            if (thought.isEmpty()) thought = s.value(QStringLiteral("thinking_delta")).toString();
            if (thought.isEmpty() && (stepType == QLatin1String("thinking") || stepType == QLatin1String("thought"))) {
                thought = s.value(QStringLiteral("text_delta")).toString();
                if (thought.isEmpty()) thought = s.value(QStringLiteral("text")).toString();
                if (thought.isEmpty()) thought = s.value(QStringLiteral("thought")).toString();
            }
            if (!thought.isEmpty()) {
                emitThinkingText(state, thought);
            }

            if (stepType == QLatin1String("agent_response")) {
                const QString delta = s.value(QStringLiteral("text_delta")).toString();
                if (!delta.isEmpty()) {
                    if (s.contains(QStringLiteral("step_index"))) {
                        const int idx = s.value(QStringLiteral("step_index")).toInt(-1);
                        if (idx != -1 && idx != state.lastAgyStep) {
                            if (state.lastAgyStep != -1) state.needTextBreak = true;
                            state.lastAgyStep = idx;
                        }
                    }
                    emitDeltaText(state, delta);
                } else if (s.value(QStringLiteral("state")).toString() == QLatin1String("DONE") &&
                           s.value(QStringLiteral("usage")).toObject().value(QStringLiteral("thinking_tokens")).toInt() > 0) {
                    state.statusText = QStringLiteral("Thinking…");
                }
            } else if (!s.value(QStringLiteral("tool_name")).toString().isEmpty() || stepType.contains(QStringLiteral("tool"))) {
                QJsonObject params = s.value(QStringLiteral("tool_info")).toObject().value(QStringLiteral("parameters")).toObject();
                if (params.isEmpty()) params = s.value(QStringLiteral("tool_input")).toObject();
                if (params.isEmpty()) params = s.value(QStringLiteral("args")).toObject();
                const QString toolName = !s.value(QStringLiteral("tool_name")).toString().isEmpty()
                    ? s.value(QStringLiteral("tool_name")).toString()
                    : (!s.value(QStringLiteral("tool_info")).toObject().value(QStringLiteral("name")).toString().isEmpty()
                           ? s.value(QStringLiteral("tool_info")).toObject().value(QStringLiteral("name")).toString()
                           : stepType);
                const QString id = s.contains(QStringLiteral("step_index"))
                    ? QStringLiteral("agy-%1").arg(s.value(QStringLiteral("step_index")).toInt())
                    : toolName;
                const QString actState = s.value(QStringLiteral("state")).toString() == QLatin1String("DONE")
                    ? QStringLiteral("done")
                    : QStringLiteral("running");
                upsertActivity(state, id, formatToolStatus(toolName, params), actState);
            }
        } else if (ev == QLatin1String("result") && obj.value(QStringLiteral("result")).isObject()) {
            const QJsonObject res = obj.value(QStringLiteral("result")).toObject();
            finishRunningActivities(state);
            const QString rcid = res.value(QStringLiteral("conversation_id")).toString();
            if (!rcid.isEmpty()) state.sessionId = rcid;
            const QString resp = res.value(QStringLiteral("response")).toString();
            if (!resp.isEmpty() && !state.sawDelta) {
                emitDeltaText(state, resp);
            }
        }
        return;
    }

    if (format == QLatin1String("claude")) {
        const QString sid = obj.value(QStringLiteral("session_id")).toString();
        if (!sid.isEmpty()) state.sessionId = sid;

        const QString type = obj.value(QStringLiteral("type")).toString();
        if (type == QLatin1String("stream_event") && obj.value(QStringLiteral("event")).isObject()) {
            const QJsonObject ev = obj.value(QStringLiteral("event")).toObject();
            const QString evType = ev.value(QStringLiteral("type")).toString();
            if (evType == QLatin1String("message_start")) {
                state.sawMsgText = false;
                state.sawMsgThinking = false;
                state.toolDrafts.clear();
            } else if (evType == QLatin1String("content_block_start") && ev.value(QStringLiteral("content_block")).isObject()) {
                const QJsonObject b = ev.value(QStringLiteral("content_block")).toObject();
                const QString bType = b.value(QStringLiteral("type")).toString();
                if (bType == QLatin1String("thinking")) {
                    state.needThinkingBreak = !state.thinking.isEmpty();
                } else if (bType == QLatin1String("text")) {
                    state.needTextBreak = !state.text.isEmpty();
                } else if (bType == QLatin1String("tool_use")) {
                    startToolDraft(state, ev.value(QStringLiteral("index")).toInt(),
                                   b.value(QStringLiteral("id")).toString(),
                                   b.value(QStringLiteral("name")).toString());
                }
            } else if (evType == QLatin1String("content_block_delta") && ev.value(QStringLiteral("delta")).isObject()) {
                const QJsonObject d = ev.value(QStringLiteral("delta")).toObject();
                const QString dType = d.value(QStringLiteral("type")).toString();
                if (dType == QLatin1String("thinking_delta")) {
                    emitThinkingText(state, d.value(QStringLiteral("thinking")).toString());
                } else if (dType == QLatin1String("text_delta")) {
                    emitDeltaText(state, d.value(QStringLiteral("text")).toString());
                } else if (dType == QLatin1String("input_json_delta")) {
                    appendToolDraft(state, ev.value(QStringLiteral("index")).toInt(),
                                    d.value(QStringLiteral("partial_json")).toString());
                }
            }
        } else if (type == QLatin1String("assistant") && obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("content")).isArray()) {
            const QJsonArray content = obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("content")).toArray();
            for (const QJsonValue& v : content) {
                const QJsonObject block = v.toObject();
                const QString bType = block.value(QStringLiteral("type")).toString();
                if (bType == QLatin1String("thinking") && !state.sawMsgThinking) {
                    const QString t = block.value(QStringLiteral("thinking")).toString();
                    if (!t.isEmpty()) {
                        state.needThinkingBreak = !state.thinking.isEmpty();
                        emitThinkingText(state, t);
                    }
                } else if (bType == QLatin1String("text") && !state.sawMsgText) {
                    const QString t = block.value(QStringLiteral("text")).toString();
                    if (!t.isEmpty()) {
                        state.needTextBreak = !state.text.isEmpty();
                        emitDeltaText(state, t);
                    }
                } else if (bType == QLatin1String("tool_use")) {
                    upsertActivity(state,
                                   block.value(QStringLiteral("id")).toString(),
                                   formatToolStatus(block.value(QStringLiteral("name")).toString(),
                                                    block.value(QStringLiteral("input")).toObject()),
                                   QStringLiteral("running"));
                }
            }
            state.sawMsgText = false;
            state.sawMsgThinking = false;
            state.toolDrafts.clear();
        } else if (type == QLatin1String("user") && obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("content")).isArray()) {
            const QJsonArray content = obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("content")).toArray();
            for (const QJsonValue& v : content) {
                const QJsonObject block = v.toObject();
                if (block.value(QStringLiteral("type")).toString() == QLatin1String("tool_result")) {
                    const QString tid = block.value(QStringLiteral("tool_use_id")).toString();
                    if (!tid.isEmpty()) {
                        upsertActivity(state, tid, QString(),
                                       block.value(QStringLiteral("is_error")).toBool() ? QStringLiteral("error") : QStringLiteral("done"));
                    }
                }
            }
        } else if (type == QLatin1String("result")) {
            finishRunningActivities(state);
            const QString res = obj.value(QStringLiteral("result")).toString();
            if (!res.isEmpty() && !state.sawDelta) {
                emitDeltaText(state, res);
            }
        }
        return;
    }

    if (format == QLatin1String("codex")) {
        const QString tid = obj.value(QStringLiteral("thread_id")).toString();
        if (!tid.isEmpty()) state.sessionId = tid;
        if (!obj.value(QStringLiteral("item")).isObject()) return;

        const QJsonObject item = obj.value(QStringLiteral("item")).toObject();
        const QString id = item.value(QStringLiteral("id")).toString();
        const QString itemType = item.value(QStringLiteral("type")).toString();
        const bool completed = (obj.value(QStringLiteral("type")).toString() == QLatin1String("item.completed"));
        auto itemState = [completed](bool hasErr) {
            return completed ? (hasErr ? QStringLiteral("error") : QStringLiteral("done")) : QStringLiteral("running");
        };

        if (itemType == QLatin1String("reasoning")) {
            const QString t = item.value(QStringLiteral("text")).toString();
            if (!t.isEmpty()) emitSnapshotText(state, QStringLiteral("thinking"), id.isEmpty() ? QStringLiteral("reasoning") : id, t);
        } else if (itemType == QLatin1String("agent_message")) {
            const QString t = item.value(QStringLiteral("text")).toString();
            if (!t.isEmpty()) emitSnapshotText(state, QStringLiteral("text"), id.isEmpty() ? QStringLiteral("message") : id, t);
        } else if (itemType == QLatin1String("command_execution")) {
            QJsonObject in;
            in.insert(QStringLiteral("command"), item.value(QStringLiteral("command")).toString());
            const bool errExit = item.contains(QStringLiteral("exit_code")) && item.value(QStringLiteral("exit_code")).toInt() != 0;
            upsertActivity(state, id, formatToolStatus(QStringLiteral("bash"), in), itemState(errExit));
        } else if (itemType == QLatin1String("file_change")) {
            upsertActivity(state, id, formatCodexFileChange(item.value(QStringLiteral("changes")).toArray()), itemState(false));
        } else if (itemType == QLatin1String("mcp_tool_call")) {
            const QString toolName = item.value(QStringLiteral("tool")).toString(QStringLiteral("tool"));
            const bool hasErr = !item.value(QStringLiteral("error")).isNull() && !item.value(QStringLiteral("error")).isUndefined();
            upsertActivity(state, id, formatToolStatus(toolName, item.value(QStringLiteral("arguments")).toObject()), itemState(hasErr));
        } else if (itemType == QLatin1String("web_search")) {
            upsertActivity(state, id.isEmpty() ? QStringLiteral("web_search") : id, QStringLiteral("Searching web"), itemState(false));
        }
        return;
    }

    if (format == QLatin1String("pi")) {
        const QString type = obj.value(QStringLiteral("type")).toString();
        if (type == QLatin1String("session") && !obj.value(QStringLiteral("id")).toString().isEmpty()) {
            state.sessionId = obj.value(QStringLiteral("id")).toString();
        }
        if (type == QLatin1String("message_start") &&
            obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("role")).toString() == QLatin1String("assistant")) {
            state.sawMsgText = false;
            state.sawMsgThinking = false;
            state.toolDrafts.clear();
        } else if (type == QLatin1String("message_update") && obj.value(QStringLiteral("assistantMessageEvent")).isObject()) {
            const QJsonObject ev = obj.value(QStringLiteral("assistantMessageEvent")).toObject();
            const QString evType = ev.value(QStringLiteral("type")).toString();
            const int idx = ev.value(QStringLiteral("contentIndex")).toInt();
            if (evType == QLatin1String("thinking_start")) {
                state.needThinkingBreak = !state.thinking.isEmpty();
            } else if (evType == QLatin1String("thinking_delta")) {
                emitThinkingText(state, ev.value(QStringLiteral("delta")).toString());
            } else if (evType == QLatin1String("thinking_end") && !state.sawMsgThinking) {
                emitThinkingText(state, ev.value(QStringLiteral("content")).toString());
            } else if (evType == QLatin1String("text_start")) {
                state.needTextBreak = !state.text.isEmpty();
            } else if (evType == QLatin1String("text_delta")) {
                emitDeltaText(state, ev.value(QStringLiteral("delta")).toString());
            } else if (evType == QLatin1String("text_end") && !state.sawMsgText) {
                state.needTextBreak = !state.text.isEmpty();
                emitDeltaText(state, ev.value(QStringLiteral("content")).toString());
            } else if (evType == QLatin1String("toolcall_start")) {
                const QJsonArray content = ev.value(QStringLiteral("partial")).toObject().value(QStringLiteral("content")).toArray();
                const QJsonObject tc = (idx >= 0 && idx < content.size()) ? content[idx].toObject() : QJsonObject{};
                QString tid = ev.value(QStringLiteral("id")).toString();
                if (tid.isEmpty()) tid = tc.value(QStringLiteral("id")).toString();
                QString tname = ev.value(QStringLiteral("toolName")).toString();
                if (tname.isEmpty()) tname = ev.value(QStringLiteral("name")).toString();
                if (tname.isEmpty()) tname = tc.value(QStringLiteral("name")).toString();
                startToolDraft(state, idx, tid, tname);
            } else if (evType == QLatin1String("toolcall_delta")) {
                appendToolDraft(state, idx, ev.value(QStringLiteral("delta")).toString());
            } else if (evType == QLatin1String("toolcall_end") && ev.value(QStringLiteral("toolCall")).isObject()) {
                const QJsonObject tc = ev.value(QStringLiteral("toolCall")).toObject();
                const QString tid = tc.value(QStringLiteral("id")).toString(QStringLiteral("tool-%1").arg(idx));
                const QString tname = tc.value(QStringLiteral("name")).toString(tc.value(QStringLiteral("toolName")).toString());
                const QJsonObject args = tc.contains(QStringLiteral("arguments"))
                    ? tc.value(QStringLiteral("arguments")).toObject()
                    : tc.value(QStringLiteral("args")).toObject();
                upsertActivity(state, tid, formatToolStatus(tname, args), QStringLiteral("running"));
            }
        } else if (type == QLatin1String("tool_execution_start")) {
            const QString tname = obj.value(QStringLiteral("toolName")).toString(obj.value(QStringLiteral("name")).toString());
            const QString tid = obj.value(QStringLiteral("toolCallId")).toString(tname);
            const QJsonObject args = obj.contains(QStringLiteral("args"))
                ? obj.value(QStringLiteral("args")).toObject()
                : obj.value(QStringLiteral("input")).toObject();
            upsertActivity(state, tid, formatToolStatus(tname, args), QStringLiteral("running"));
        } else if (type == QLatin1String("tool_execution_end")) {
            const QString tname = obj.value(QStringLiteral("toolName")).toString(obj.value(QStringLiteral("name")).toString());
            const QString tid = obj.value(QStringLiteral("toolCallId")).toString(tname);
            upsertActivity(state, tid, QString(), obj.value(QStringLiteral("isError")).toBool() ? QStringLiteral("error") : QStringLiteral("done"));
        } else if (type == QLatin1String("auto_retry_start")) {
            const int attempt = obj.value(QStringLiteral("attempt")).toInt(1);
            const QString maxA = obj.contains(QStringLiteral("maxAttempts"))
                ? QString::number(obj.value(QStringLiteral("maxAttempts")).toInt())
                : QStringLiteral("?");
            state.statusText = QStringLiteral("Retrying (%1/%2)…").arg(attempt).arg(maxA);
        } else if (type == QLatin1String("compaction_start")) {
            state.statusText = QStringLiteral("Compacting context…");
        } else if (type == QLatin1String("message_end") &&
                   obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("role")).toString() == QLatin1String("assistant")) {
            const QJsonArray content = obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("content")).toArray();
            for (const QJsonValue& v : content) {
                const QJsonObject block = v.toObject();
                const QString bType = block.value(QStringLiteral("type")).toString();
                if (bType == QLatin1String("thinking") && !state.sawMsgThinking) {
                    emitThinkingText(state, block.value(QStringLiteral("thinking")).toString());
                } else if (bType == QLatin1String("text") && !state.sawMsgText) {
                    state.needTextBreak = !state.text.isEmpty();
                    emitDeltaText(state, block.value(QStringLiteral("text")).toString());
                }
            }
            state.sawMsgText = false;
            state.sawMsgThinking = false;
            state.toolDrafts.clear();
        }
        return;
    }

    if (format == QLatin1String("opencode")) {
        QString sid = obj.value(QStringLiteral("sessionID")).toString();
        if (sid.isEmpty()) sid = obj.value(QStringLiteral("session_id")).toString();
        if (sid.isEmpty()) sid = obj.value(QStringLiteral("session")).toString();
        if (!sid.isEmpty()) state.sessionId = sid;

        const QString type = obj.value(QStringLiteral("type")).toString();
        const QJsonObject part = obj.value(QStringLiteral("part")).toObject();
        const QString partType = part.value(QStringLiteral("type")).toString();

        if (type == QLatin1String("reasoning") || partType == QLatin1String("reasoning")) {
            QString thought = obj.value(QStringLiteral("delta")).toString();
            if (thought.isEmpty()) thought = part.value(QStringLiteral("text")).toString();
            if (thought.isEmpty()) thought = obj.value(QStringLiteral("text")).toString();
            emitThinkingText(state, thought);
        } else if (type == QLatin1String("tool_use") || partType == QLatin1String("tool")) {
            QString id = part.value(QStringLiteral("callID")).toString();
            if (id.isEmpty()) id = part.value(QStringLiteral("id")).toString();
            if (id.isEmpty()) id = obj.value(QStringLiteral("id")).toString();
            const QJsonObject st = part.value(QStringLiteral("state")).toObject();
            QString label = st.value(QStringLiteral("title")).toString();
            if (label.isEmpty()) {
                const QString toolName = part.value(QStringLiteral("tool")).toString(obj.value(QStringLiteral("tool")).toString(QStringLiteral("tool")));
                label = formatToolStatus(toolName, st.value(QStringLiteral("input")).toObject());
            }
            const QString stStr = st.value(QStringLiteral("status")).toString();
            const QString actState = stStr == QLatin1String("error")
                ? QStringLiteral("error")
                : (stStr == QLatin1String("completed") ? QStringLiteral("done") : QStringLiteral("running"));
            upsertActivity(state, id, label, actState);
        } else if (type == QLatin1String("step_start") || partType == QLatin1String("step-start")) {
            state.statusText = QStringLiteral("Thinking…");
        } else {
            QString text = obj.value(QStringLiteral("delta")).toString();
            if (text.isEmpty()) text = obj.value(QStringLiteral("text")).toString();
            if (text.isEmpty()) text = part.value(QStringLiteral("text")).toString();
            if (text.isEmpty()) text = obj.value(QStringLiteral("message")).toObject().value(QStringLiteral("text")).toString();
            emitDeltaText(state, text);
        }
    }
}

void AgentChatController::seedPreviewConversation(const QString& vmName,
                                                  const QString& agentId,
                                                  const QString& modelId) {
    if (m_agents.isEmpty()) {
        m_agents = {
            makeOption(QStringLiteral("claude"), QStringLiteral("Claude Code")),
            makeOption(QStringLiteral("codex"), QStringLiteral("Codex")),
            makeOption(QStringLiteral("agy"), QStringLiteral("Antigravity")),
        };
        emit agentsChanged();
    }
    m_selectedAgent = agentId;
    emit selectedAgentChanged();

    if (m_models.isEmpty()) {
        m_models = {
            makeOption(QStringLiteral("opus"), QStringLiteral("Opus")),
            makeOption(QStringLiteral("sonnet"), QStringLiteral("Sonnet")),
            makeOption(QStringLiteral("haiku"), QStringLiteral("Haiku")),
        };
        emit modelsChanged();
    }
    m_selectedModel = modelId;
    emit selectedModelChanged();

    QVariantMap vm;
    vm.insert(QStringLiteral("name"), vmName);
    QVariantMap host;
    host.insert(QStringLiteral("id"), QStringLiteral("local"));
    host.insert(QStringLiteral("name"), QStringLiteral("Local"));
    host.insert(QStringLiteral("isLocal"), true);
    setActiveVm(vm, host);

    VmChatSession& session = m_sessions[m_activeVmKey];
    session.sessionAgent = agentId;
    session.messages.clear();

    QVariantMap m1;
    m1.insert(QStringLiteral("id"), m_nextMessageId++);
    m1.insert(QStringLiteral("role"), QStringLiteral("user"));
    m1.insert(QStringLiteral("text"), QStringLiteral("Check system health, take a screenshot, and verify no services failed."));
    m1.insert(QStringLiteral("thinking"), QString());
    m1.insert(QStringLiteral("activities"), QVariantList{});
    m1.insert(QStringLiteral("streaming"), false);
    session.messages.append(m1);

    QVariantList acts;
    QVariantMap a1;
    a1.insert(QStringLiteral("id"), QStringLiteral("t1"));
    a1.insert(QStringLiteral("label"), QStringLiteral("Running vm_exec"));
    a1.insert(QStringLiteral("state"), QStringLiteral("done"));
    acts.append(a1);
    QVariantMap a2;
    a2.insert(QStringLiteral("id"), QStringLiteral("t2"));
    a2.insert(QStringLiteral("label"), QStringLiteral("Capturing screenshot"));
    a2.insert(QStringLiteral("state"), QStringLiteral("done"));
    acts.append(a2);
    QVariantMap a3;
    a3.insert(QStringLiteral("id"), QStringLiteral("t3"));
    a3.insert(QStringLiteral("label"), QStringLiteral("Reading VM logs"));
    a3.insert(QStringLiteral("state"), QStringLiteral("done"));
    acts.append(a3);

    QVariantMap m2;
    m2.insert(QStringLiteral("id"), m_nextMessageId++);
    m2.insert(QStringLiteral("role"), QStringLiteral("assistant"));
    m2.insert(QStringLiteral("text"),
              QStringLiteral("%1 is healthy: no failed units, crashes, or OOM kills.\n\n"
                             "| Check | Result |\n"
                             "|---|---|\n"
                             "| **System state** | `running`, up 3h 14m |\n"
                             "| **Disk `/`** | 8.4 GB of 30 GB used (28%) |\n"
                             "| **Failed units** | 0 system, 0 user |\n\n"
                             "- **Screen:** Hyprland desktop is up with `ghostty` focused.\n"
                             "- **Ready:** ask anytime to snapshot or run tests.").arg(vmName));
    m2.insert(QStringLiteral("thinking"),
              QStringLiteral("Inspecting guest health with vm_exec, then verifying live display state via vm_screenshot."));
    m2.insert(QStringLiteral("activities"), acts);
    m2.insert(QStringLiteral("streaming"), false);
    session.messages.append(m2);

    emit messagesChanged();
}

void AgentChatController::renderMarkdown(QQuickTextDocument* quickDoc,
                                         const QString& markdown,
                                         const QVariantMap& style) {
    if (!quickDoc) return;
    applyMarkdownToDocument(quickDoc->textDocument(), markdown, style);
}

void AgentChatController::applyMarkdownToDocument(QTextDocument* doc,
                                                  const QString& markdown,
                                                  const QVariantMap& style) {
    if (!doc) return;

    auto colorOr = [&style](const QString& key, const char* fallback) -> QColor {
        const QVariant v = style.value(key);
        if (v.canConvert<QColor>()) {
            const QColor c = v.value<QColor>();
            if (c.isValid()) return c;
        }
        return QColor(QLatin1String(fallback));
    };

    const QString uiFont = style.value(QStringLiteral("uiFont")).toString().trimmed().isEmpty()
        ? QStringLiteral("Sans")
        : style.value(QStringLiteral("uiFont")).toString();
    const QString monoFont = style.value(QStringLiteral("monoFont")).toString().trimmed().isEmpty()
        ? QStringLiteral("monospace")
        : style.value(QStringLiteral("monoFont")).toString();
    const int basePx = std::max(10, style.value(QStringLiteral("fontPixelSize"), 13).toInt());
    const int codePx = std::max(9, basePx - 1);

    const QColor fg = colorOr(QStringLiteral("foreground"), "#c0caf5");
    const QColor muted = colorOr(QStringLiteral("muted"), "#565f89");
    const QColor accent = colorOr(QStringLiteral("accent"), "#7aa2f7");
    const QColor border = colorOr(QStringLiteral("border"), "#292e42");
    const QColor codeBg = colorOr(QStringLiteral("codeBg"), "#24283b");
    const QColor codeBlockBg = colorOr(QStringLiteral("codeBlockBg"), "#16161e");
    const QColor tableHeaderBg = colorOr(QStringLiteral("tableHeaderBg"), "#24283b");

    doc->setDocumentMargin(0);
    doc->setIndentWidth(18);
    QFont baseFont(uiFont);
    baseFont.setPixelSize(basePx);
    doc->setDefaultFont(baseFont);

    doc->setMarkdown(markdown, QTextDocument::MarkdownFeatures(QTextDocument::MarkdownDialectGitHub) | QTextDocument::MarkdownNoHTML);

    // Style all GFM tables cleanly for the narrow drawer
    std::function<void(QTextFrame*)> styleFrames = [&](QTextFrame* frame) {
        if (!frame) return;
        for (QTextFrame* child : frame->childFrames()) {
            if (auto* table = qobject_cast<QTextTable*>(child)) {
                QTextTableFormat tf = table->format();
                tf.setWidth(QTextLength(QTextLength::PercentageLength, 100));
                tf.setBorder(1);
                tf.setBorderStyle(QTextFrameFormat::BorderStyle_Solid);
                tf.setBorderBrush(border);
                tf.setBorderCollapse(true);
                tf.setCellPadding(6);
                tf.setCellSpacing(0);
                tf.setTopMargin(8);
                tf.setBottomMargin(8);
                table->setFormat(tf);

                for (int r = 0; r < table->rows(); ++r) {
                    for (int c = 0; c < table->columns(); ++c) {
                        QTextTableCell cell = table->cellAt(r, c);
                        QTextTableCellFormat cf = cell.format().toTableCellFormat();
                        cf.setBorder(1);
                        cf.setBorderStyle(QTextFrameFormat::BorderStyle_Solid);
                        cf.setBorderBrush(border);
                        if (r == 0) {
                            cf.setBackground(tableHeaderBg);
                        }
                        cell.setFormat(cf);
                    }
                }
            }
            styleFrames(child);
        }
    };
    styleFrames(doc->rootFrame());

    auto isCodeBlock = [](const QTextBlock& b) -> bool {
        if (!b.isValid()) return false;
        const QTextBlockFormat bf = b.blockFormat();
        return bf.hasProperty(QTextFormat::BlockCodeFence) || bf.nonBreakableLines();
    };

    for (QTextBlock block = doc->begin(); block.isValid(); block = block.next()) {
        QTextCursor blockCursor(block);
        QTextBlockFormat bf = block.blockFormat();
        const int headingLevel = bf.headingLevel();
        const bool codeBlk = isCodeBlock(block);
        const bool isQuote = bf.hasProperty(QTextFormat::BlockQuoteLevel);
        const bool isHr = bf.hasProperty(QTextFormat::BlockTrailingHorizontalRulerWidth);
        const bool inTable = blockCursor.currentTable() != nullptr;
        const bool inList = block.textList() != nullptr;

        if (codeBlk) {
            bf.setNonBreakableLines(false);
            bf.setBackground(codeBlockBg);
            bf.setLeftMargin(8);
            bf.setRightMargin(8);
            bf.setTopMargin(isCodeBlock(block.previous()) ? 0 : 6);
            bf.setBottomMargin(isCodeBlock(block.next()) ? 0 : 8);
            bf.setLineHeight(130, QTextBlockFormat::ProportionalHeight);
        } else if (headingLevel > 0) {
            bf.setTopMargin(block == doc->begin() ? 0 : 10);
            bf.setBottomMargin(4);
            bf.setLineHeight(125, QTextBlockFormat::ProportionalHeight);
        } else if (isHr) {
            bf.setTopMargin(6);
            bf.setBottomMargin(6);
        } else if (isQuote) {
            bf.setLeftMargin(12);
            bf.setTopMargin(4);
            bf.setBottomMargin(4);
            bf.setLineHeight(135, QTextBlockFormat::ProportionalHeight);
        } else if (inTable) {
            bf.setTopMargin(0);
            bf.setBottomMargin(0);
            bf.setLineHeight(130, QTextBlockFormat::ProportionalHeight);
        } else if (inList) {
            bf.setTopMargin(2);
            bf.setBottomMargin(3);
            bf.setLineHeight(135, QTextBlockFormat::ProportionalHeight);
        } else {
            bf.setTopMargin(0);
            bf.setBottomMargin(block.next().isValid() ? 7 : 0);
            bf.setLineHeight(135, QTextBlockFormat::ProportionalHeight);
        }
        blockCursor.setBlockFormat(bf);

        if (isHr) {
            QTextCharFormat hrFmt;
            hrFmt.setForeground(border);
            blockCursor.setBlockCharFormat(hrFmt);
            continue;
        }

        if (inList) {
            QTextCharFormat listFmt = block.charFormat();
            listFmt.setForeground(muted);
            blockCursor.setBlockCharFormat(listFmt);
        }

        if (codeBlk) {
            QTextCharFormat cf;
            cf.setFontFamilies({monoFont});
            cf.setProperty(QTextFormat::FontPixelSize, codePx);
            cf.setForeground(fg);
            blockCursor.select(QTextCursor::BlockUnderCursor);
            blockCursor.mergeCharFormat(cf);
            continue;
        }

        int targetPx = basePx;
        if (headingLevel == 1) targetPx = basePx + 3;
        else if (headingLevel == 2) targetPx = basePx + 2;
        else if (headingLevel == 3) targetPx = basePx + 1;

        for (auto it = block.begin(); !it.atEnd(); ++it) {
            const QTextFragment frag = it.fragment();
            if (!frag.isValid() || frag.length() <= 0) continue;

            QTextCharFormat orig = frag.charFormat();
            QTextCharFormat next = orig;
            next.clearProperty(QTextFormat::FontSizeAdjustment);
            next.clearProperty(QTextFormat::FontPointSize);

            if (orig.isAnchor()) {
                next.setFontFamilies({orig.fontFixedPitch() ? monoFont : uiFont});
                next.setProperty(QTextFormat::FontPixelSize, orig.fontFixedPitch() ? codePx : targetPx);
                next.setForeground(accent);
                next.setFontUnderline(true);
            } else if (orig.fontFixedPitch()) {
                next.setFontFamilies({monoFont});
                next.setProperty(QTextFormat::FontPixelSize, codePx);
                next.setForeground(isQuote ? muted : fg);
                next.setBackground(codeBg);
            } else {
                next.setFontFamilies({uiFont});
                next.setProperty(QTextFormat::FontPixelSize, targetPx);
                next.setForeground(isQuote ? muted : fg);
                if (headingLevel > 0 || orig.fontWeight() >= QFont::Bold) {
                    next.setFontWeight(QFont::DemiBold);
                }
            }

            QTextCursor fragCursor(doc);
            fragCursor.setPosition(frag.position());
            fragCursor.setPosition(frag.position() + frag.length(), QTextCursor::KeepAnchor);
            fragCursor.setCharFormat(next);
        }
    }
}

} // namespace omamox
