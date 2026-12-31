#include "agent_chat_controller.h"
#include "omamox_controller.h"

#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QTemporaryDir>
#include <QTextBlock>
#include <QTextDocument>
#include <QTextFrame>
#include <QTextTable>
#include <QtTest/QtTest>

using namespace omamox;

class TestAgentChat : public QObject {
    Q_OBJECT

private slots:
    void buildCommandClaudeLocalAndRemote() {
        QVariantMap vm;
        vm.insert(QStringLiteral("name"), QStringLiteral("dev-box"));
        vm.insert(QStringLiteral("state"), QStringLiteral("running"));
        vm.insert(QStringLiteral("vcpus"), 4);
        vm.insert(QStringLiteral("memory_mb"), 4096);

        QVariantMap localHost;
        localHost.insert(QStringLiteral("id"), QStringLiteral("local"));
        localHost.insert(QStringLiteral("name"), QStringLiteral("Local"));
        localHost.insert(QStringLiteral("isLocal"), true);

        const AgentCommandSpec localSpec = AgentChatController::buildCommand(
            QStringLiteral("claude"),
            QStringLiteral("Check logs"),
            QStringLiteral("sess-123"),
            QStringLiteral("opus"),
            vm,
            localHost,
            QStringLiteral("/tmp/mcp.json"),
            QStringLiteral("/home/user/.claude-work"));

        QCOMPARE(localSpec.program, QStringLiteral("claude"));
        QCOMPARE(localSpec.format, QStringLiteral("claude"));
        QVERIFY(localSpec.error.isEmpty());
        QCOMPARE(localSpec.extraEnv.value(QStringLiteral("CLAUDE_CONFIG_DIR")), QStringLiteral("/home/user/.claude-work"));
        QVERIFY(localSpec.args.contains(QStringLiteral("--permission-mode")));
        QVERIFY(localSpec.args.contains(QStringLiteral("auto")));
        QVERIFY(localSpec.args.contains(QStringLiteral("--mcp-config")));
        QVERIFY(localSpec.args.contains(QStringLiteral("/tmp/mcp.json")));
        QVERIFY(localSpec.args.contains(QStringLiteral("--model")));
        QVERIFY(localSpec.args.contains(QStringLiteral("opus")));
        QVERIFY(localSpec.args.contains(QStringLiteral("--resume")));
        QVERIFY(localSpec.args.contains(QStringLiteral("sess-123")));
        QVERIFY(localSpec.args.contains(QStringLiteral("--append-system-prompt")));
        QCOMPARE(localSpec.args.last(), QStringLiteral("Check logs"));

        const QJsonObject mcpRoot = QJsonDocument::fromJson(localSpec.mcpConfigJson.toUtf8()).object();
        const QJsonObject omamoxSrv = mcpRoot.value(QStringLiteral("mcpServers")).toObject().value(QStringLiteral("omamox")).toObject();
        const QString cmd = omamoxSrv.value(QStringLiteral("command")).toString();
        QVERIFY(cmd == QStringLiteral("omamox") || cmd.endsWith(QStringLiteral("/omamox")));
        const QJsonArray mcpArgs = omamoxSrv.value(QStringLiteral("args")).toArray();
        QCOMPARE(mcpArgs.size(), 3);
        QCOMPARE(mcpArgs[0].toString(), QStringLiteral("mcp"));
        QCOMPARE(mcpArgs[1].toString(), QStringLiteral("--vm"));
        QCOMPARE(mcpArgs[2].toString(), QStringLiteral("dev-box"));

        // Remote host adds --addr and --token before mcp --vm
        QVariantMap remoteHost;
        remoteHost.insert(QStringLiteral("id"), QStringLiteral("h1"));
        remoteHost.insert(QStringLiteral("name"), QStringLiteral("Studio"));
        remoteHost.insert(QStringLiteral("isLocal"), false);
        remoteHost.insert(QStringLiteral("url"), QStringLiteral("https://box.ts.net:8090"));
        remoteHost.insert(QStringLiteral("token"), QStringLiteral("secret-tok"));

        const AgentCommandSpec remoteSpec = AgentChatController::buildCommand(
            QStringLiteral("claude"), QStringLiteral("Hi"), QString(), QString(), vm, remoteHost, QStringLiteral("/tmp/m.json"));
        const QJsonArray rArgs = QJsonDocument::fromJson(remoteSpec.mcpConfigJson.toUtf8())
                                     .object()
                                     .value(QStringLiteral("mcpServers")).toObject()
                                     .value(QStringLiteral("omamox")).toObject()
                                     .value(QStringLiteral("args")).toArray();
        QCOMPARE(rArgs.size(), 7);
        QCOMPARE(rArgs[0].toString(), QStringLiteral("--addr"));
        QCOMPARE(rArgs[1].toString(), QStringLiteral("https://box.ts.net:8090"));
        QCOMPARE(rArgs[2].toString(), QStringLiteral("--token"));
        QCOMPARE(rArgs[3].toString(), QStringLiteral("secret-tok"));
        QCOMPARE(rArgs[4].toString(), QStringLiteral("mcp"));
        QCOMPARE(rArgs[5].toString(), QStringLiteral("--vm"));
        QCOMPARE(rArgs[6].toString(), QStringLiteral("dev-box"));

        // Remote SSH host runs MCP over ssh -T -o BatchMode=yes <sshHost> omamox mcp --vm <vm>
        QVariantMap sshHost;
        sshHost.insert(QStringLiteral("id"), QStringLiteral("h2"));
        sshHost.insert(QStringLiteral("name"), QStringLiteral("mbu-fd"));
        sshHost.insert(QStringLiteral("isLocal"), false);
        sshHost.insert(QStringLiteral("sshHost"), QStringLiteral("dhh@mbu-fd"));

        const AgentCommandSpec claudeSsh = AgentChatController::buildCommand(
            QStringLiteral("claude"), QStringLiteral("Hi"), QString(), QString(), vm, sshHost, QStringLiteral("/tmp/s.json"));
        const QJsonObject sshSrv = QJsonDocument::fromJson(claudeSsh.mcpConfigJson.toUtf8())
                                       .object()
                                       .value(QStringLiteral("mcpServers")).toObject()
                                       .value(QStringLiteral("omamox")).toObject();
        QCOMPARE(sshSrv.value(QStringLiteral("command")).toString(), QStringLiteral("ssh"));
        const QJsonArray sshArgs = sshSrv.value(QStringLiteral("args")).toArray();
        QCOMPARE(sshArgs.size(), 8);
        QCOMPARE(sshArgs[0].toString(), QStringLiteral("-T"));
        QCOMPARE(sshArgs[1].toString(), QStringLiteral("-o"));
        QCOMPARE(sshArgs[2].toString(), QStringLiteral("BatchMode=yes"));
        QCOMPARE(sshArgs[3].toString(), QStringLiteral("dhh@mbu-fd"));
        QCOMPARE(sshArgs[4].toString(), QStringLiteral("omamox"));
        QCOMPARE(sshArgs[5].toString(), QStringLiteral("mcp"));
        QCOMPARE(sshArgs[6].toString(), QStringLiteral("--vm"));
        QCOMPARE(sshArgs[7].toString(), QStringLiteral("dev-box"));

        const AgentCommandSpec codexSsh = AgentChatController::buildCommand(
            QStringLiteral("codex"), QStringLiteral("Inspect"), QString(), QString(), vm, sshHost);
        QVERIFY(codexSsh.args.contains(QStringLiteral("mcp_servers.omamox.command=\"ssh\"")));
        QVERIFY(codexSsh.args.contains(
            QStringLiteral("mcp_servers.omamox.args=[\"-T\",\"-o\",\"BatchMode=yes\",\"dhh@mbu-fd\",\"omamox\",\"mcp\",\"--vm\",\"dev-box\"]")));

        const AgentCommandSpec agySsh = AgentChatController::buildCommand(
            QStringLiteral("agy"), QStringLiteral("Status?"), QString(), QString(), vm, sshHost);
        const int sshPrintIdx = agySsh.args.indexOf(QStringLiteral("--print"));
        QVERIFY(sshPrintIdx >= 0 && sshPrintIdx + 1 < agySsh.args.size());
        QVERIFY(agySsh.args[sshPrintIdx + 1].contains(QStringLiteral("ssh dhh@mbu-fd omamox exec dev-box")));
    }

    void buildCommandCodexAndCliAgents() {
        QVariantMap vm{{QStringLiteral("name"), QStringLiteral("tiny-test")}, {QStringLiteral("state"), QStringLiteral("running")}};
        QVariantMap host{{QStringLiteral("id"), QStringLiteral("local")}, {QStringLiteral("isLocal"), true}};

        // Codex turn 1 & resume
        const AgentCommandSpec codex1 = AgentChatController::buildCommand(
            QStringLiteral("codex"), QStringLiteral("Inspect screen"), QString(), QStringLiteral("gpt-5.3-codex"), vm, host, QString(), QStringLiteral("/tmp/codex-home"));
        QCOMPARE(codex1.program, QStringLiteral("codex"));
        QCOMPARE(codex1.format, QStringLiteral("codex"));
        QCOMPARE(codex1.extraEnv.value(QStringLiteral("CODEX_HOME")), QStringLiteral("/tmp/codex-home"));
        QVERIFY(codex1.args.contains(QStringLiteral("exec")));
        QVERIFY(codex1.args.contains(QStringLiteral("--dangerously-bypass-approvals-and-sandbox")));
        QVERIFY(codex1.args.contains(QStringLiteral("--skip-git-repo-check")));
        QVERIFY(codex1.args.contains(QStringLiteral("--json")));
        QVERIFY(std::any_of(codex1.args.begin(), codex1.args.end(), [](const QString& arg) {
            return arg.startsWith(QStringLiteral("mcp_servers.omamox.command=\"")) && arg.endsWith(QStringLiteral("omamox\""));
        }));
        QVERIFY(codex1.args.contains(QStringLiteral("mcp_servers.omamox.args=[\"mcp\",\"--vm\",\"tiny-test\"]")));
        QVERIFY(codex1.args.last().contains(QStringLiteral("tiny-test")));
        QVERIFY(codex1.args.last().contains(QStringLiteral("Inspect screen")));

        const AgentCommandSpec codex2 = AgentChatController::buildCommand(
            QStringLiteral("codex"), QStringLiteral("Follow up"), QStringLiteral("thr_99"), QString(), vm, host);
        QVERIFY(codex2.args.contains(QStringLiteral("resume")));
        QVERIFY(codex2.args.contains(QStringLiteral("thr_99")));
        QCOMPARE(codex2.args.last(), QStringLiteral("Follow up"));

        // Antigravity
        const AgentCommandSpec agy = AgentChatController::buildCommand(
            QStringLiteral("agy"), QStringLiteral("Status?"), QString(), QStringLiteral("gemini-3"), vm, host);
        QCOMPARE(agy.program, QStringLiteral("agy"));
        QCOMPARE(agy.format, QStringLiteral("agy"));
        QVERIFY(agy.args.contains(QStringLiteral("--dangerously-skip-permissions")));
        QVERIFY(agy.args.contains(QStringLiteral("--output-format")));
        QVERIFY(agy.args.contains(QStringLiteral("stream-json")));
        const int printIdx = agy.args.indexOf(QStringLiteral("--print"));
        QVERIFY(printIdx >= 0 && printIdx + 1 < agy.args.size());
        QVERIFY(agy.args[printIdx + 1].contains(QStringLiteral("omamox exec tiny-test")));

        // OpenCode
        const AgentCommandSpec oc = AgentChatController::buildCommand(
            QStringLiteral("opencode"), QStringLiteral("Snap it"), QStringLiteral("oc-1"), QStringLiteral("anthropic/sonnet"), vm, host);
        QCOMPARE(oc.program, QStringLiteral("opencode"));
        QCOMPARE(oc.args.mid(0, 3), (QStringList{QStringLiteral("run"), QStringLiteral("--format"), QStringLiteral("json")}));
        QVERIFY(oc.args.contains(QStringLiteral("--session")));
        QVERIFY(oc.args.contains(QStringLiteral("oc-1")));
        QCOMPARE(oc.args.last(), QStringLiteral("Snap it"));

        // Pi & Local
        const AgentCommandSpec pi = AgentChatController::buildCommand(
            QStringLiteral("pi"), QStringLiteral("Check disk"), QString(), QStringLiteral("openai/gpt-5"), vm, host);
        QCOMPARE(pi.program, QStringLiteral("pi"));
        QCOMPARE(pi.format, QStringLiteral("pi"));
        QVERIFY(pi.args.contains(QStringLiteral("--mode")));
        QVERIFY(pi.args.contains(QStringLiteral("json")));
        QVERIFY(pi.args.contains(QStringLiteral("--model")));

        const AgentCommandSpec localBad = AgentChatController::buildCommand(
            QStringLiteral("local"), QStringLiteral("Hi"), QString(), QStringLiteral("qwen"), vm, host);
        QVERIFY(!localBad.error.isEmpty());

        const AgentCommandSpec localOk = AgentChatController::buildCommand(
            QStringLiteral("local"), QStringLiteral("Hi"), QString(), QStringLiteral("qwen"), vm, host, QString(), QString(),
            {QStringLiteral("/ext.js"), QStringLiteral("omarchy-local"), QStringLiteral("qwen3")});
        QVERIFY(localOk.error.isEmpty());
        QCOMPARE(localOk.program, QStringLiteral("pi"));
        QVERIFY(localOk.args.contains(QStringLiteral("--extension")));
        QVERIFY(localOk.args.contains(QStringLiteral("/ext.js")));
        QVERIFY(localOk.args.contains(QStringLiteral("--provider")));
        QVERIFY(localOk.args.contains(QStringLiteral("omarchy-local")));
    }

    void parseNdjsonClaude() {
        StreamParseState st;
        AgentChatController::parseNdjsonLine(QStringLiteral("claude"),
            QStringLiteral(R"({"type":"stream_event","session_id":"c-42","event":{"type":"message_start"}})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("claude"),
            QStringLiteral(R"({"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("claude"),
            QStringLiteral(R"({"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Planning check"}}})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("claude"),
            QStringLiteral(R"({"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"mcp__omamox__vm_exec"}}})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("claude"),
            QStringLiteral(R"({"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_1","is_error":false}]}})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("claude"),
            QStringLiteral(R"({"type":"stream_event","event":{"type":"content_block_start","index":2,"content_block":{"type":"text"}}})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("claude"),
            QStringLiteral(R"({"type":"stream_event","event":{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"All green."}}})"), st);

        QCOMPARE(st.sessionId, QStringLiteral("c-42"));
        QCOMPARE(st.thinking, QStringLiteral("Planning check"));
        QCOMPARE(st.text, QStringLiteral("All green."));
        QCOMPARE(st.activities.size(), 1);
        QCOMPARE(st.activities[0].label, QStringLiteral("Running vm_exec"));
        QCOMPARE(st.activities[0].state, QStringLiteral("done"));
    }

    void parseNdjsonCodex() {
        StreamParseState st;
        AgentChatController::parseNdjsonLine(QStringLiteral("codex"),
            QStringLiteral(R"({"type":"thread.started","thread_id":"thr_7"})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("codex"),
            QStringLiteral(R"({"type":"item.started","item":{"id":"m1","type":"mcp_tool_call","tool":"vm_screenshot","arguments":{}}})"), st);
        QCOMPARE(st.activities.size(), 1);
        QCOMPARE(st.activities[0].label, QStringLiteral("Capturing screenshot"));
        QCOMPARE(st.activities[0].state, QStringLiteral("running"));

        AgentChatController::parseNdjsonLine(QStringLiteral("codex"),
            QStringLiteral(R"({"type":"item.completed","item":{"id":"m1","type":"mcp_tool_call","tool":"vm_screenshot","arguments":{}}})"), st);
        QCOMPARE(st.activities[0].state, QStringLiteral("done"));

        AgentChatController::parseNdjsonLine(QStringLiteral("codex"),
            QStringLiteral(R"({"type":"item.updated","item":{"id":"msg1","type":"agent_message","text":"Screen"}})"), st);
        AgentChatController::parseNdjsonLine(QStringLiteral("codex"),
            QStringLiteral(R"({"type":"item.completed","item":{"id":"msg1","type":"agent_message","text":"Screen looks crisp."}})"), st);
        // Second distinct agent_message item (e.g. final_answer after commentary) must get a paragraph break
        AgentChatController::parseNdjsonLine(QStringLiteral("codex"),
            QStringLiteral(R"({"type":"item.completed","item":{"id":"msg2","type":"agent_message","text":"Done."}})"), st);

        QCOMPARE(st.sessionId, QStringLiteral("thr_7"));
        QCOMPARE(st.text, QStringLiteral("Screen looks crisp.\n\nDone."));
    }

    void parseNdjsonAgyOpencodePi() {
        // Antigravity
        StreamParseState agy;
        AgentChatController::parseNdjsonLine(QStringLiteral("agy"),
            QStringLiteral(R"({"event":"step_update","step_update":{"conversation_id":"conv-9","step_index":1,"tool_name":"run_command","tool_input":{"CommandLine":"omamox click dev 100 200"},"state":"RUNNING"}})"), agy);
        AgentChatController::parseNdjsonLine(QStringLiteral("agy"),
            QStringLiteral(R"({"event":"step_update","step_update":{"step_index":1,"tool_name":"run_command","tool_input":{"CommandLine":"omamox click dev 100 200"},"state":"DONE"}})"), agy);
        AgentChatController::parseNdjsonLine(QStringLiteral("agy"),
            QStringLiteral(R"({"event":"step_update","step_update":{"step_index":2,"step_type":"agent_response","text_delta":"Clicked OK."}})"), agy);
        QCOMPARE(agy.sessionId, QStringLiteral("conv-9"));
        QCOMPARE(agy.activities.size(), 1);
        QCOMPARE(agy.activities[0].label, QStringLiteral("Clicking screen"));
        QCOMPARE(agy.activities[0].state, QStringLiteral("done"));
        QCOMPARE(agy.text, QStringLiteral("Clicked OK."));

        // OpenCode
        StreamParseState oc;
        AgentChatController::parseNdjsonLine(QStringLiteral("opencode"),
            QStringLiteral(R"({"sessionID":"oc-5","type":"tool_use","part":{"callID":"c1","type":"tool","tool":"vm_mouse","state":{"status":"completed","input":{"action":"scroll"}}}})"), oc);
        AgentChatController::parseNdjsonLine(QStringLiteral("opencode"),
            QStringLiteral(R"({"type":"text","part":{"text":"Scrolled down."}})"), oc);
        QCOMPARE(oc.sessionId, QStringLiteral("oc-5"));
        QCOMPARE(oc.activities.size(), 1);
        QCOMPARE(oc.activities[0].label, QStringLiteral("Scrolling screen"));
        QCOMPARE(oc.activities[0].state, QStringLiteral("done"));
        QCOMPARE(oc.text, QStringLiteral("Scrolled down."));

        // Pi
        StreamParseState pi;
        AgentChatController::parseNdjsonLine(QStringLiteral("pi"),
            QStringLiteral(R"({"type":"session","id":"pi-8"})"), pi);
        AgentChatController::parseNdjsonLine(QStringLiteral("pi"),
            QStringLiteral(R"({"type":"tool_execution_start","toolCallId":"p1","toolName":"vm_snapshot_create","args":{"name":"pre"}})"), pi);
        AgentChatController::parseNdjsonLine(QStringLiteral("pi"),
            QStringLiteral(R"({"type":"tool_execution_end","toolCallId":"p1","toolName":"vm_snapshot_create","isError":false})"), pi);
        AgentChatController::parseNdjsonLine(QStringLiteral("pi"),
            QStringLiteral(R"({"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Snapshot saved."}})"), pi);
        QCOMPARE(pi.sessionId, QStringLiteral("pi-8"));
        QCOMPARE(pi.activities.size(), 1);
        QCOMPARE(pi.activities[0].label, QStringLiteral("Creating snapshot"));
        QCOMPARE(pi.activities[0].state, QStringLiteral("done"));
        QCOMPARE(pi.text, QStringLiteral("Snapshot saved."));
    }

    void modelParsersAndPerVmSessions() {
        const QVariantList agyModels = AgentChatController::parseAgyModelsOutput(
            QStringLiteral("m-low    Gemini 3 Pro (Low)\nm-high   Gemini 3 Pro (High)\nm-fast   Flash\n"));
        QCOMPARE(agyModels.size(), 2);
        QCOMPARE(agyModels[0].toMap().value(QStringLiteral("id")).toString(), QStringLiteral("m-high"));
        QCOMPARE(agyModels[0].toMap().value(QStringLiteral("label")).toString(), QStringLiteral("Gemini 3 Pro"));

        const QVariantList piModels = AgentChatController::parsePiModelsOutput(
            QStringLiteral("provider   model      ctx\nanthropic  claude-4   200k\nopenai     gpt-5      128k\n"));
        QCOMPARE(piModels.size(), 2);
        QCOMPARE(piModels[0].toMap().value(QStringLiteral("id")).toString(), QStringLiteral("anthropic/claude-4"));

        const QVariantList localModels = AgentChatController::parseLocalStatusModels(
            QByteArray(R"({"models":{"qwen3":{"name":"Qwen 3","kind":"text","unit":"active","sub_state":"running"}}})"),
            QByteArray(R"({"models":{"mac/llama":{"name":"Llama","kind":"text","paired":true,"unit":"active","offline":false}}})"));
        QCOMPARE(localModels.size(), 2);
        QCOMPARE(localModels[0].toMap().value(QStringLiteral("running")).toBool(), true);
        QCOMPARE(localModels[1].toMap().value(QStringLiteral("label")).toString(), QStringLiteral("Llama (mac)"));

        // Per-VM session isolation
        AgentChatController chat(/*autoDiscover=*/false);
        chat.seedPreviewConversation(QStringLiteral("vm-a"));
        QCOMPARE(chat.messages().size(), 2);

        QVariantMap vmB{{QStringLiteral("name"), QStringLiteral("vm-b")}};
        QVariantMap host{{QStringLiteral("id"), QStringLiteral("local")}, {QStringLiteral("isLocal"), true}};
        chat.setActiveVm(vmB, host);
        QCOMPARE(chat.messages().size(), 0);

        QVariantMap vmA{{QStringLiteral("name"), QStringLiteral("vm-a")}};
        chat.setActiveVm(vmA, host);
        QCOMPARE(chat.messages().size(), 2);

        // clearSessionForVm removes only the deleted VM's transcript
        chat.seedPreviewConversation(QStringLiteral("vm-b"));
        QCOMPARE(chat.messages().size(), 2);
        chat.clearSessionForVm(QStringLiteral("vm-a"));
        QCOMPARE(chat.messages().size(), 2); // vm-b untouched
        chat.setActiveVm(vmA, host);
        QCOMPARE(chat.messages().size(), 0); // vm-a cleared

        chat.setActiveVm(vmB, host);
        chat.clearSession();
        QCOMPARE(chat.messages().size(), 0);
    }

    void startupOptionsSelectVmWhenLoaded() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        OmamoxController app(tmp.filePath(QStringLiteral("hosts.json")), /*autoStartPolling=*/false);
        app.setStartupOptions(/*openNew=*/false, QStringLiteral("dev-box"), QStringLiteral("screen"));
        QCOMPARE(app.startupVmName(), QStringLiteral("dev-box"));
        QCOMPARE(app.startupTab(), QStringLiteral("screen"));
        QVERIFY(app.selectedVmName().isEmpty());

        QVariantMap vm{{QStringLiteral("name"), QStringLiteral("dev-box")}, {QStringLiteral("state"), QStringLiteral("running")}};
        app.seedPreviewState({}, {vm});
        QCOMPARE(app.selectedVmName(), QStringLiteral("dev-box"));
        QVERIFY(app.startupVmName().isEmpty());
        app.consumeStartupTab();
        QVERIFY(app.startupTab().isEmpty());
    }

    void rendersMarkdownTablesCodeListsAndBlocksRawHtml() {
        QTextDocument doc;
        QVariantMap style;
        style.insert(QStringLiteral("uiFont"), QStringLiteral("Sans"));
        style.insert(QStringLiteral("monoFont"), QStringLiteral("Monospace"));
        style.insert(QStringLiteral("fontPixelSize"), 13);
        style.insert(QStringLiteral("foreground"), QColor(QStringLiteral("#c0caf5")));
        style.insert(QStringLiteral("muted"), QColor(QStringLiteral("#565f89")));
        style.insert(QStringLiteral("accent"), QColor(QStringLiteral("#7aa2f7")));
        style.insert(QStringLiteral("border"), QColor(QStringLiteral("#292e42")));
        style.insert(QStringLiteral("codeBg"), QColor(QStringLiteral("#24283b")));
        style.insert(QStringLiteral("codeBlockBg"), QColor(QStringLiteral("#16161e")));
        style.insert(QStringLiteral("tableHeaderBg"), QColor(QStringLiteral("#24283b")));

        const QString md = QStringLiteral(
            "## Status\n\n"
            "| Check | Result |\n"
            "|---|---|\n"
            "| **State** | `running` |\n"
            "| **Disk `/`** | 5.6 GB |\n\n"
            "- **Logs:** see [journal](https://example.com) and `sshd`\n"
            "- Literal <b>html</b> stays escaped\n\n"
            "```bash\n"
            "systemctl --failed\n"
            "```\n");

        AgentChatController::applyMarkdownToDocument(&doc, md, style);

        // Table parsed and styled with 100% width and theme border
        QTextTable* table = nullptr;
        for (QTextFrame* child : doc.rootFrame()->childFrames()) {
            if (auto* t = qobject_cast<QTextTable*>(child)) {
                table = t;
                break;
            }
        }
        QVERIFY(table != nullptr);
        QCOMPARE(table->rows(), 3);
        QCOMPARE(table->columns(), 2);
        QCOMPARE(table->format().borderBrush().color(), QColor(QStringLiteral("#292e42")));
        QCOMPARE(table->cellAt(0, 0).format().background().color(), QColor(QStringLiteral("#24283b")));

        // Verify inline code, link, heading, and code block formatting
        bool sawHeading = false;
        bool sawInlineCode = false;
        bool sawLink = false;
        bool sawCodeBlock = false;
        for (QTextBlock b = doc.begin(); b.isValid(); b = b.next()) {
            if (b.blockFormat().headingLevel() == 2) sawHeading = true;
            if (b.text().contains(QStringLiteral("systemctl --failed")) &&
                b.blockFormat().background().color() == QColor(QStringLiteral("#16161e"))) {
                sawCodeBlock = true;
            }
            for (auto it = b.begin(); !it.atEnd(); ++it) {
                const QTextFragment frag = it.fragment();
                const QTextCharFormat cf = frag.charFormat();
                if (frag.text() == QLatin1String("running") && cf.background().color() == QColor(QStringLiteral("#24283b"))) {
                    sawInlineCode = true;
                }
                if (cf.isAnchor() && cf.anchorHref() == QLatin1String("https://example.com") &&
                    cf.foreground().color() == QColor(QStringLiteral("#7aa2f7"))) {
                    sawLink = true;
                }
            }
        }
        QVERIFY(sawHeading);
        QVERIFY(sawInlineCode);
        QVERIFY(sawLink);
        QVERIFY(sawCodeBlock);

        // Raw HTML must not be parsed as markup (MarkdownNoHTML keeps literal tags as text)
        QVERIFY(doc.toPlainText().contains(QStringLiteral("<b>html</b>")));
    }
};

QTEST_MAIN(TestAgentChat)
#include "test_agent_chat.moc"
