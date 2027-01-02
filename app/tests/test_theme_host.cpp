#include "api_client.h"
#include "host_store.h"
#include "omamox_controller.h"
#include "theme_manager.h"

#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QJsonObject>
#include <QLocalServer>
#include <QLocalSocket>
#include <QTcpServer>
#include <QTcpSocket>
#include <QTemporaryDir>
#include <QtTest/QtTest>
#include <sys/stat.h>

using namespace omamox;

class TestThemeHost : public QObject {
    Q_OBJECT

private slots:
    void parseDarkColorsToml() {
        ThemeManager tm;
        const QString toml = QStringLiteral(R"(
            accent = "#7aa2f7"
            foreground = "#c0caf5"
            background = "#1a1b26"
            color1 = "#f7768e"
            color2 = "#9ece6a"
            color3 = "#e0af68"
            color4 = "#7aa2f7"
            color8 = "#565f89"
        )");
        QVERIFY(tm.loadFromColorsToml(toml, false));
        QVERIFY(!tm.isLight());
        QCOMPARE(tm.background(), QColor(QStringLiteral("#1a1b26")));
        QCOMPARE(tm.foreground(), QColor(QStringLiteral("#c0caf5")));
        QCOMPARE(tm.accent(), QColor(QStringLiteral("#7aa2f7")));
        QCOMPARE(tm.green(), QColor(QStringLiteral("#9ece6a")));
        QCOMPARE(tm.red(), QColor(QStringLiteral("#f7768e")));
        QCOMPARE(tm.muted(), QColor(QStringLiteral("#565f89")));
        QCOMPARE(tm.ansiPalette().at(2), QColor(QStringLiteral("#9ece6a")));
    }

    void parseLightColorsTomlAndMonochromeGreen() {
        ThemeManager tm;
        const QString toml = QStringLiteral(R"(
            mode = "light"
            background = "#eff1f5"
            foreground = "#4c4f69"
            accent = "#fe640b"
            color2 = "#fe640b"
        )");
        QVERIFY(tm.loadFromColorsToml(toml, false));
        QVERIFY(tm.isLight());
        QCOMPARE(tm.background(), QColor(QStringLiteral("#eff1f5")));
        // Non-green monochrome color2 must fall back to legible status green
        QVERIFY(tm.green() != tm.accent());
        QCOMPARE(tm.green(), QColor(QStringLiteral("#34c759")));
    }

    void liveFollowsOmarchyThemeSwitch() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString currentDir = tmp.filePath(QStringLiteral("omarchy/current"));
        const QString themeDir = QDir(currentDir).filePath(QStringLiteral("theme"));
        QVERIFY(QDir().mkpath(themeDir));

        auto writeFile = [](const QString& path, const QByteArray& data) {
            QFile f(path);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            QCOMPARE(f.write(data), data.size());
        };

        writeFile(QDir(themeDir).filePath(QStringLiteral("colors.toml")),
                  "mode = \"dark\"\nbackground = \"#1a1b26\"\nforeground = \"#a9b1d6\"\naccent = \"#7aa2f7\"\n");

        ThemeManager tm(nullptr, currentDir);
        QVERIFY(!tm.isLight());
        QCOMPARE(tm.background(), QColor(QStringLiteral("#1a1b26")));
        QCOMPARE(tm.accent(), QColor(QStringLiteral("#7aa2f7")));

        // Simulate Omarchy 4 atomic theme switch (replace theme dir + bump theme.generation)
        QSignalSpy spy(&tm, &ThemeManager::themeChanged);
        const QString nextTheme = tmp.filePath(QStringLiteral("next-theme"));
        QVERIFY(QDir().mkpath(nextTheme));
        writeFile(QDir(nextTheme).filePath(QStringLiteral("colors.toml")),
                  "mode = \"light\"\nbackground = \"#f4ede3\"\nforeground = \"#2a2018\"\naccent = \"#8a5a28\"\nbright_red = \"#9c4527\"\n");
        QVERIFY(QDir(themeDir).removeRecursively());
        QVERIFY(QDir().rename(nextTheme, themeDir));
        writeFile(QDir(currentDir).filePath(QStringLiteral("theme.generation")), "2\n");

        QTRY_VERIFY_WITH_TIMEOUT(spy.count() >= 1 && tm.isLight(), 2000);
        QCOMPARE(tm.background(), QColor(QStringLiteral("#f4ede3")));
        QCOMPARE(tm.foreground(), QColor(QStringLiteral("#2a2018")));
        QCOMPARE(tm.accent(), QColor(QStringLiteral("#8a5a28")));
        QCOMPARE(tm.ansiPalette().at(9), QColor(QStringLiteral("#9c4527")));
    }

    void hostStoreCorruptFilePreserved() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString cfgPath = tmp.filePath(QStringLiteral("omamox/hosts.json"));
        QVERIFY(QDir().mkpath(QFileInfo(cfgPath).dir().absolutePath()));

        const QByteArray broken = "{ \"hosts\": [ { \"name\": \"prod\", \"token\": \"keep-me\" ";
        {
            QFile f(cfgPath);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            QCOMPARE(f.write(broken), broken.size());
        }

        HostStore store(cfgPath);
        QVERIFY(store.isCorrupt());
        QVERIFY(!store.lastError().isEmpty());
        QCOMPARE(store.hosts().size(), 1);
        QVERIFY(store.hosts().first().isLocal);

        // Saving must refuse to overwrite the corrupt file
        QVERIFY(!store.save());
        QVERIFY(!store.lastError().isEmpty());

        QFile after(cfgPath);
        QVERIFY(after.open(QIODevice::ReadOnly));
        QCOMPARE(after.readAll(), broken);
    }

    void hostStorePersistenceAndMode0600() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString cfgPath = tmp.filePath(QStringLiteral("omamox/hosts.json"));

        HostStore store(cfgPath);
        QCOMPARE(store.hosts().size(), 1);
        QVERIFY(store.hosts().first().isLocal);

        // Derived display name when name is blank
        const HostConfig derived = store.addRemoteHost(QStringLiteral("dhh@mbu-fd"));
        QCOMPARE(derived.sshHost, QStringLiteral("dhh@mbu-fd"));
        QCOMPARE(derived.name, QStringLiteral("mbu-fd"));
        QVERIFY(derived.isRemoteSsh());
        QCOMPARE(derived.toVariantMap().value(QStringLiteral("sshHost")).toString(), QStringLiteral("dhh@mbu-fd"));

        // Explicit display name
        const HostConfig named = store.addRemoteHost(QStringLiteral("mbu-fd"), QStringLiteral("Studio Box"));
        QCOMPARE(named.sshHost, QStringLiteral("mbu-fd"));
        QCOMPARE(named.name, QStringLiteral("Studio Box"));
        QVERIFY(store.selectHost(derived.id));
        QVERIFY(store.save());

        // Check strict 0600 permissions
        struct stat st{};
        QCOMPARE(::stat(cfgPath.toLocal8Bit().constData(), &st), 0);
        QCOMPARE(st.st_mode & 0777, mode_t(0600));

        // Reload in fresh HostStore
        HostStore reloaded(cfgPath);
        QCOMPARE(reloaded.hosts().size(), 3);
        QCOMPARE(reloaded.activeHostId(), derived.id);
        QCOMPARE(reloaded.activeHost().name, QStringLiteral("mbu-fd"));
        QCOMPARE(reloaded.activeHost().sshHost, QStringLiteral("dhh@mbu-fd"));
        QVERIFY(reloaded.activeHost().isRemoteSsh());

        // Update host with blank name re-derives display name
        QVERIFY(reloaded.updateHost(derived.id, QStringLiteral("root@workstation"), QString()));
        QCOMPARE(reloaded.activeHost().sshHost, QStringLiteral("root@workstation"));
        QCOMPARE(reloaded.activeHost().name, QStringLiteral("workstation"));

        // Cannot remove local host; can remove remote hosts
        QVERIFY(!reloaded.removeHost(QStringLiteral("local")));
        QVERIFY(reloaded.removeHost(derived.id));
        QVERIFY(reloaded.removeHost(named.id));
        QCOMPARE(reloaded.hosts().size(), 1);
        QCOMPARE(reloaded.activeHostId(), QStringLiteral("local"));
    }

    void hostStoreBackwardCompatLegacyUrl() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString cfgPath = tmp.filePath(QStringLiteral("omamox/hosts.json"));
        QVERIFY(QDir().mkpath(QFileInfo(cfgPath).dir().absolutePath()));

        const QByteArray legacyJson =
            "{\n"
            "  \"active_host_id\": \"legacy-1\",\n"
            "  \"hosts\": [\n"
            "    { \"id\": \"local\", \"name\": \"Local\", \"is_local\": true },\n"
            "    {\n"
            "      \"id\": \"legacy-1\",\n"
            "      \"name\": \"DevHost\",\n"
            "      \"is_local\": false,\n"
            "      \"url\": \"https://devhost.tail32f559.ts.net\",\n"
            "      \"token\": \"secret-bearer-token\",\n"
            "      \"use_tailscale_ssh\": true\n"
            "    }\n"
            "  ]\n"
            "}\n";
        {
            QFile f(cfgPath);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            QCOMPARE(f.write(legacyJson), legacyJson.size());
        }

        HostStore store(cfgPath);
        QCOMPARE(store.hosts().size(), 2);
        QCOMPARE(store.activeHostId(), QStringLiteral("legacy-1"));
        QVERIFY(!store.activeHost().isRemoteSsh());
        QVERIFY(store.activeHost().sshHost.isEmpty());
        QCOMPARE(store.activeHost().url, QStringLiteral("https://devhost.tail32f559.ts.net"));
        QCOMPARE(store.activeHost().token, QStringLiteral("secret-bearer-token"));
        QVERIFY(store.activeHost().useTailscaleSsh);

        // Saving preserves legacy fields until migrated
        QVERIFY(store.save());
        HostStore reloaded(cfgPath);
        QCOMPARE(reloaded.activeHost().url, QStringLiteral("https://devhost.tail32f559.ts.net"));
        QCOMPARE(reloaded.activeHost().token, QStringLiteral("secret-bearer-token"));
        QVERIFY(reloaded.activeHost().useTailscaleSsh);

        // Updating with an SSH host migrates off legacy URL fields
        QVERIFY(reloaded.updateHost(QStringLiteral("legacy-1"), QStringLiteral("dhh@devhost"), QString()));
        QVERIFY(reloaded.activeHost().isRemoteSsh());
        QCOMPARE(reloaded.activeHost().sshHost, QStringLiteral("dhh@devhost"));
        QCOMPARE(reloaded.activeHost().name, QStringLiteral("devhost"));
        QVERIFY(reloaded.activeHost().url.isEmpty());
        QVERIFY(reloaded.activeHost().token.isEmpty());
        QVERIFY(!reloaded.activeHost().useTailscaleSsh);
    }

    void apiClientParseChunkedAndContentLength() {
        const QByteArray chunked =
            "HTTP/1.1 200 OK\r\n"
            "Content-Type: application/json\r\n"
            "Transfer-Encoding: chunked\r\n"
            "\r\n"
            "10\r\n"
            "{\"hostname\":\"ok\"\r\n"
            "1\r\n"
            "}\r\n"
            "0\r\n\r\n";

        const ApiResponse r1 = ApiClient::parseHttpResponse(chunked);
        QVERIFY(r1.ok());
        QCOMPARE(r1.status, 200);
        QCOMPARE(r1.json.object().value(QStringLiteral("hostname")).toString(), QStringLiteral("ok"));

        const QByteArray errResp =
            "HTTP/1.1 404 Not Found\r\n"
            "Content-Type: application/json\r\n"
            "Content-Length: 26\r\n"
            "\r\n"
            "{\"error\":\"vm not found!!\"}";
        const ApiResponse r2 = ApiClient::parseHttpResponse(errResp);
        QVERIFY(!r2.ok());
        QCOMPARE(r2.status, 404);
        QCOMPARE(r2.error, QStringLiteral("vm not found!!"));

        // Short body under Content-Length must return an explicit error
        const QByteArray shortResp =
            "HTTP/1.1 200 OK\r\n"
            "Content-Type: application/json\r\n"
            "Content-Length: 50\r\n"
            "\r\n"
            "{\"partial\":true}";
        const ApiResponse r3 = ApiClient::parseHttpResponse(shortResp);
        QVERIFY(!r3.ok());
        QVERIFY(!r3.error.isEmpty());

        // Huge chunk size that would overflow pos + chunkSize must fail cleanly
        bool chunkOk = true;
        ApiClient::decodeChunkedBody(QByteArrayLiteral("7fffffffffffffff\r\nabc\r\n0\r\n\r\n"), &chunkOk);
        QVERIFY(!chunkOk);
    }

    void apiClientUnixSocketRoundTrip() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString sockPath = tmp.filePath(QStringLiteral("omamoxd.sock"));

        QLocalServer server;
        QVERIFY(server.listen(sockPath));

        QByteArray seenRequest;
        QObject::connect(&server, &QLocalServer::newConnection, &server, [&]() {
            QLocalSocket* conn = server.nextPendingConnection();
            QObject::connect(conn, &QLocalSocket::readyRead, conn, [conn, &seenRequest]() {
                seenRequest.append(conn->readAll());
                if (seenRequest.contains("\r\n\r\n")) {
                    const QByteArray body = "{\"hostname\":\"local-test\",\"cpu_cores\":8}";
                    const QByteArray resp =
                        "HTTP/1.1 200 OK\r\n"
                        "Content-Type: application/json\r\n"
                        "Content-Length: " + QByteArray::number(body.size()) + "\r\n"
                        "\r\n" + body;
                    // Deliberately keep connection open to verify completion on full Content-Length
                    conn->write(resp);
                    conn->flush();
                }
            });
        });

        ApiClient client;
        HostConfig localHost;
        localHost.id = QStringLiteral("local");
        localHost.name = QStringLiteral("Local");
        localHost.isLocal = true;
        client.setTarget(localHost, sockPath);

        bool gotReply = false;
        ApiResponse reply;
        client.get(QStringLiteral("/api/v1/host"), [&](const ApiResponse& r) {
            reply = r;
            gotReply = true;
        });

        QTRY_VERIFY_WITH_TIMEOUT(gotReply, 3000);
        QVERIFY(reply.ok());
        QCOMPARE(reply.json.object().value(QStringLiteral("hostname")).toString(), QStringLiteral("local-test"));
        QCOMPARE(reply.json.object().value(QStringLiteral("cpu_cores")).toInt(), 8);
        QVERIFY(seenRequest.startsWith("GET /api/v1/host HTTP/1.1\r\n"));
    }

    void apiClientDestructionAbortsInFlightWithoutCallback() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString sockPath = tmp.filePath(QStringLiteral("inflight.sock"));

        QLocalServer server;
        QVERIFY(server.listen(sockPath));
        // Server accepts connection and never replies
        QObject::connect(&server, &QLocalServer::newConnection, &server, [&]() {
            server.nextPendingConnection();
        });

        bool callbackFired = false;
        {
            ApiClient client;
            HostConfig localHost;
            localHost.id = QStringLiteral("local");
            localHost.name = QStringLiteral("Local");
            localHost.isLocal = true;
            client.setTarget(localHost, sockPath);
            client.get(QStringLiteral("/api/v1/host"), [&](const ApiResponse&) {
                callbackFired = true;
            }, 60000);
            QCoreApplication::processEvents();
        }
        QCoreApplication::processEvents();
        QVERIFY(!callbackFired);
    }

    void controllerAutoStartsLocalDaemonOnceAndChecksImageUpdates() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());

        const QString runDir = tmp.filePath(QStringLiteral("run"));
        QVERIFY(QDir().mkpath(runDir));
        const QString sockPath = QDir(runDir).filePath(QStringLiteral("omamoxd.sock"));
        const QString markerPath = tmp.filePath(QStringLiteral("started.log"));

        qputenv("OMAMOX_RUNTIME_DIR", runDir.toUtf8());
        qputenv("OMAMOX_LISTEN", QByteArrayLiteral("127.0.0.1:1"));
        auto restoreEnv = qScopeGuard([]() {
            qunsetenv("OMAMOX_RUNTIME_DIR");
            qunsetenv("OMAMOX_LISTEN");
        });

        // Write a tiny fake systemctl script that records invocations
        const QString fakeScript = tmp.filePath(QStringLiteral("fake-systemctl.sh"));
        {
            QFile f(fakeScript);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            f.write("#!/bin/sh\necho started >> \"$1\"\nexit 0\n");
            f.close();
            QVERIFY(QFile::setPermissions(fakeScript, QFileDevice::ReadOwner | QFileDevice::WriteOwner | QFileDevice::ExeOwner));
        }

        OmamoxController controller(tmp.filePath(QStringLiteral("hosts.json")), /*autoStartPolling=*/false);
        controller.setLocalDaemonAutoStartCommand(fakeScript, {markerPath});

        // 1. First refresh fails to reach local daemon -> triggers async auto-start script once
        controller.refreshAll();
        QTRY_VERIFY_WITH_TIMEOUT(QFileInfo::exists(markerPath), 3000);

        // Start a mock local Unix socket daemon responding to /api/v1/host, /api/v1/images/updates, and POST /api/v1/images/update
        QLocalServer server;
        QVERIFY(server.listen(sockPath));
        bool sawUpdatePost = false;
        QObject::connect(&server, &QLocalServer::newConnection, &server, [&]() {
            QLocalSocket* conn = server.nextPendingConnection();
            auto buf = std::make_shared<QByteArray>();
            QObject::connect(conn, &QLocalSocket::readyRead, conn, [conn, buf, &sawUpdatePost]() {
                buf->append(conn->readAll());
                const qsizetype hdrEnd = buf->indexOf("\r\n\r\n");
                if (hdrEnd < 0) return;
                const QByteArray firstLine = buf->left(buf->indexOf("\r\n"));
                QByteArray body = "{}";
                int code = 200;
                if (firstLine.startsWith("GET /api/v1/host ")) {
                    body = "{\"hostname\":\"local-auto\",\"cpu_cores\":4}";
                } else if (firstLine.startsWith("GET /api/v1/images/pulls")) {
                    body = sawUpdatePost
                        ? "[{\"id\":\"pull-1\",\"name\":\"omarchy-cloud-2026.12.28.559\",\"status\":\"running\",\"percent\":15}]"
                        : "[]";
                } else if (firstLine.startsWith("GET /api/v1/images/updates")) {
                    body = "{\"available\":true,\"current_name\":\"omarchy-cloud-2026.12.27.558\",\"latest_version\":\"2026.12.28.559\",\"latest_name\":\"omarchy-cloud-2026.12.28.559\",\"size_bytes\":2575237120,\"url\":\"https://nightly.omarchy.org/cloud-edge/latest.qcow2\"}";
                } else if (firstLine.startsWith("POST /api/v1/images/update ")) {
                    sawUpdatePost = true;
                    code = 202;
                    body = "{\"id\":\"pull-1\",\"name\":\"omarchy-cloud-2026.12.28.559\",\"status\":\"running\",\"percent\":10}";
                } else if (firstLine.startsWith("GET /api/v1/vms") || firstLine.startsWith("GET /api/v1/images") || firstLine.startsWith("GET /api/v1/presets") || firstLine.startsWith("GET /api/v1/recipes")) {
                    body = "[]";
                }
                const QByteArray resp =
                    "HTTP/1.1 " + QByteArray::number(code) + " OK\r\n"
                    "Content-Type: application/json\r\n"
                    "Content-Length: " + QByteArray::number(body.size()) + "\r\n"
                    "Connection: close\r\n\r\n" + body;
                conn->write(resp);
                conn->flush();
                conn->disconnectFromServer();
            });
        });

        // 2. Controller re-polls automatically once fake-systemctl exits and becomes connected + loads imageUpdate
        QTRY_VERIFY_WITH_TIMEOUT(controller.connected(), 4000);
        QCOMPARE(controller.hostInfo().value(QStringLiteral("hostname")).toString(), QStringLiteral("local-auto"));
        QTRY_VERIFY_WITH_TIMEOUT(controller.imageUpdate().value(QStringLiteral("available")).toBool(), 3000);
        QCOMPARE(controller.imageUpdate().value(QStringLiteral("latest_name")).toString(), QStringLiteral("omarchy-cloud-2026.12.28.559"));

        // Verify auto-start was only invoked once
        {
            QFile f(markerPath);
            QVERIFY(f.open(QIODevice::ReadOnly));
            QCOMPARE(f.readAll().trimmed().split('\n').size(), 1);
        }

        // 3. pullImageUpdate posts to /api/v1/images/update and enters active pull state
        controller.pullImageUpdate();
        QTRY_VERIFY_WITH_TIMEOUT(sawUpdatePost, 3000);
        QVERIFY(controller.pullActive());
        QCOMPARE(controller.pullName(), QStringLiteral("omarchy-cloud-2026.12.28.559"));
    }

    void controllerRemoteSshCommandsAndTunnels() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString cfgPath = tmp.filePath(QStringLiteral("hosts.json"));

        // Start a mock Unix socket daemon
        const QString realSock = tmp.filePath(QStringLiteral("remote-real.sock"));
        QLocalServer unixServer;
        QVERIFY(unixServer.listen(realSock));
        QObject::connect(&unixServer, &QLocalServer::newConnection, &unixServer, [&]() {
            QLocalSocket* conn = unixServer.nextPendingConnection();
            auto buf = std::make_shared<QByteArray>();
            QObject::connect(conn, &QLocalSocket::readyRead, conn, [conn, buf]() {
                buf->append(conn->readAll());
                if (!buf->contains("\r\n\r\n")) return;
                const QByteArray firstLine = buf->left(buf->indexOf("\r\n"));
                QByteArray body = "[]";
                if (firstLine.startsWith("GET /api/v1/host ")) {
                    body = "{\"hostname\":\"mbu-fd\",\"cpu_cores\":16}";
                } else if (firstLine.startsWith("GET /api/v1/vms ")) {
                    body = "[{\"name\":\"dev-box\",\"state\":\"running\",\"os_type\":\"linux\"}]";
                } else if (firstLine.startsWith("GET /api/v1/pool ") ||
                           firstLine.startsWith("GET /api/v1/defaults ") ||
                           firstLine.startsWith("GET /api/v1/images/updates")) {
                    body = "{}";
                }
                const QByteArray resp =
                    "HTTP/1.1 200 OK\r\n"
                    "Content-Type: application/json\r\n"
                    "Content-Length: " + QByteArray::number(body.size()) + "\r\n"
                    "Connection: close\r\n\r\n" + body;
                conn->write(resp);
                conn->flush();
                conn->disconnectFromServer();
            });
        });

        // Mock ssh script: handles probe (-T) and Unix socket forward (-N -L localSock:remoteSock)
        const QString fakeSsh = tmp.filePath(QStringLiteral("fake-ssh.sh"));
        {
            QFile f(fakeSsh);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            const QByteArray script =
                "#!/bin/sh\n"
                "if [ \"$1\" = \"-T\" ]; then\n"
                "  printf 'sock:/run/user/1000/omamox/omamoxd.sock\\n'\n"
                "  exit 0\n"
                "fi\n"
                "if [ \"$1\" = \"-N\" ]; then\n"
                "  prev=''\n"
                "  for a in \"$@\"; do\n"
                "    if [ \"$prev\" = \"-L\" ]; then\n"
                "      local_sock=\"${a%%:*}\"\n"
                "      ln -sf \"" + realSock.toUtf8() + "\" \"$local_sock\"\n"
                "    fi\n"
                "    prev=\"$a\"\n"
                "  done\n"
                "  sleep 30\n"
                "  exit 0\n"
                "fi\n"
                "exit 1\n";
            f.write(script);
            f.close();
            QVERIFY(QFile::setPermissions(fakeSsh, QFileDevice::ReadOwner | QFileDevice::WriteOwner | QFileDevice::ExeOwner));
        }

        OmamoxController controller(cfgPath, /*autoStartPolling=*/false);
        controller.setSshProgram(fakeSsh);

        // Local command check
        QVariantMap vm{{QStringLiteral("name"), QStringLiteral("dev-box")}, {QStringLiteral("state"), QStringLiteral("running")}};
        QCOMPARE(controller.gliffCommandForVm(vm), QStringLiteral("omamox control dev-box"));

        // Add remote SSH host -> automatically probes, forwards Unix socket, and fetches /api/v1/host + /api/v1/vms
        controller.addHost(QStringLiteral("dhh@mbu-fd"));
        QTRY_VERIFY_WITH_TIMEOUT(controller.connected(), 4000);
        QCOMPARE(controller.hostInfo().value(QStringLiteral("hostname")).toString(), QStringLiteral("mbu-fd"));
        QTRY_COMPARE_WITH_TIMEOUT(controller.vms().size(), 1, 3000);

        // Verify remote SSH commands & desktopSpec
        QCOMPARE(controller.sshCommandForVm(vm), QStringLiteral("ssh -t dhh@mbu-fd omamox ssh dev-box"));
        QCOMPARE(controller.gliffCommandForVm(vm), QStringLiteral("ssh -t dhh@mbu-fd omamox control dev-box"));

        const QVariantMap termSsh = controller.terminalCommand(QStringLiteral("dev-box"), QStringLiteral("ssh"));
        QCOMPARE(termSsh.value(QStringLiteral("program")).toString(), QStringLiteral("ssh"));
        QCOMPARE(termSsh.value(QStringLiteral("args")).toStringList(),
                 (QStringList{QStringLiteral("-tt"), QStringLiteral("-o"), QStringLiteral("ConnectTimeout=8"),
                              QStringLiteral("-o"), QStringLiteral("ServerAliveInterval=15"),
                              QStringLiteral("dhh@mbu-fd"), QStringLiteral("omamox"), QStringLiteral("ssh"), QStringLiteral("dev-box")}));

        const QVariantMap termSerial = controller.terminalCommand(QStringLiteral("dev-box"), QStringLiteral("serial"));
        QCOMPARE(termSerial.value(QStringLiteral("program")).toString(), QStringLiteral("ssh"));
        QCOMPARE(termSerial.value(QStringLiteral("args")).toStringList(),
                 (QStringList{QStringLiteral("-tt"), QStringLiteral("-o"), QStringLiteral("ConnectTimeout=8"),
                              QStringLiteral("-o"), QStringLiteral("ServerAliveInterval=15"),
                              QStringLiteral("dhh@mbu-fd"), QStringLiteral("omamox"), QStringLiteral("ssh"), QStringLiteral("--serial"), QStringLiteral("dev-box")}));

        const QVariantMap desk = controller.desktopSpec(QStringLiteral("dev-box"));
        QCOMPARE(desk.value(QStringLiteral("gliffProgram")).toString(), QStringLiteral("ssh"));
        const QStringList gliffArgs = desk.value(QStringLiteral("gliffArgs")).toStringList();
        QVERIFY(gliffArgs.size() >= 10);
        QVERIFY(gliffArgs.contains(QStringLiteral("Compression=no")));
        QVERIFY(gliffArgs.contains(QStringLiteral("IPQoS=lowdelay")));
        QCOMPARE(gliffArgs[gliffArgs.size() - 2], QStringLiteral("dhh@mbu-fd"));
        QVERIFY(gliffArgs.last().contains(QStringLiteral("omamox-dev-box")));
        QVERIFY(gliffArgs.last().contains(QStringLiteral("gliff-server --stdio")));
        QVERIFY(!gliffArgs.last().contains(QStringLiteral("--headless")));

        // Verify SSH probe error reporting strips benign host-key warning
        const QString failSsh = tmp.filePath(QStringLiteral("fail-ssh.sh"));
        {
            QFile f(failSsh);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            f.write("#!/bin/sh\n"
                    "echo \"Warning: Permanently added 'bad-host' (ED25519) to the list of known hosts.\" >&2\n"
                    "echo \"Permission denied (publickey).\" >&2\n"
                    "exit 255\n");
            f.close();
            QVERIFY(QFile::setPermissions(failSsh, QFileDevice::ReadOwner | QFileDevice::WriteOwner | QFileDevice::ExeOwner));
        }
        controller.setSshProgram(failSsh);
        controller.addHost(QStringLiteral("bad-host"));
        QTRY_VERIFY_WITH_TIMEOUT(controller.connectionError().contains(QStringLiteral("Permission denied (publickey).")), 3000);
        QVERIFY(!controller.connected());
        QVERIFY(!controller.connectionError().contains(QStringLiteral("Permanently added")));
    }

    void controllerRemoteSshTcpTunnelAndVncFallback() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString cfgPath = tmp.filePath(QStringLiteral("hosts.json"));

        // Mock ssh script returning tcp:<token> and running a tiny Python HTTP listener on the chosen local port
        const QString fakeTcpSsh = tmp.filePath(QStringLiteral("fake-tcp-ssh.sh"));
        {
            QFile f(fakeTcpSsh);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            f.write(
                "#!/bin/sh\n"
                "if [ \"$1\" = \"-T\" ]; then\n"
                "  printf 'tcp:tok-abc-123\\n'\n"
                "  exit 0\n"
                "fi\n"
                "if [ \"$1\" = \"-N\" ]; then\n"
                "  prev=''\n"
                "  port=''\n"
                "  for a in \"$@\"; do\n"
                "    if [ \"$prev\" = \"-L\" ]; then\n"
                "      port=$(printf '%s' \"$a\" | cut -d: -f2)\n"
                "    fi\n"
                "    prev=\"$a\"\n"
                "  done\n"
                "  exec python3 -c '\n"
                "import http.server, sys\n"
                "port = int(sys.argv[1])\n"
                "class H(http.server.BaseHTTPRequestHandler):\n"
                "    def do_GET(self):\n"
                "        if self.headers.get(\"Authorization\") != \"Bearer tok-abc-123\":\n"
                "            self.send_response(401)\n"
                "            self.end_headers()\n"
                "            return\n"
                "        body = b\"[]\"\n"
                "        if self.path == \"/api/v1/host\":\n"
                "            body = b\"{\\\"hostname\\\":\\\"tcp-host\\\",\\\"cpu_cores\\\":8}\"\n"
                "        elif self.path == \"/api/v1/vms\":\n"
                "            body = b\"[{\\\"name\\\":\\\"win-box\\\",\\\"state\\\":\\\"running\\\",\\\"os_type\\\":\\\"windows\\\"}]\"\n"
                "        elif self.path in (\"/api/v1/pool\", \"/api/v1/defaults\", \"/api/v1/images/updates\"):\n"
                "            body = b\"{}\"\n"
                "        self.send_response(200)\n"
                "        self.send_header(\"Content-Type\", \"application/json\")\n"
                "        self.send_header(\"Content-Length\", str(len(body)))\n"
                "        self.end_headers()\n"
                "        self.wfile.write(body)\n"
                "    def log_message(self, *args): pass\n"
                "http.server.HTTPServer((\"127.0.0.1\", port), H).serve_forever()\n"
                "' \"$port\"\n"
                "fi\n"
                "exit 1\n");
            f.close();
            QVERIFY(QFile::setPermissions(fakeTcpSsh, QFileDevice::ReadOwner | QFileDevice::WriteOwner | QFileDevice::ExeOwner));
        }

        OmamoxController controller(cfgPath, /*autoStartPolling=*/false);
        controller.setSshProgram(fakeTcpSsh);
        controller.addHost(QStringLiteral("dhh@tcp-box"));

        QTRY_VERIFY_WITH_TIMEOUT(controller.connected(), 5000);
        QCOMPARE(controller.hostInfo().value(QStringLiteral("hostname")).toString(), QStringLiteral("tcp-host"));
        QTRY_COMPARE_WITH_TIMEOUT(controller.vms().size(), 1, 3000);

        const QVariantMap desk = controller.desktopSpec(QStringLiteral("win-box"));
        QVERIFY(desk.value(QStringLiteral("preferVnc")).toBool());
        const QString vncUrl = desk.value(QStringLiteral("vncWsUrl")).toString();
        QVERIFY(vncUrl.startsWith(QStringLiteral("ws://127.0.0.1:")));
        QVERIFY(vncUrl.endsWith(QStringLiteral("/api/v1/vms/win-box/ws/vnc")));
        QCOMPARE(desk.value(QStringLiteral("vncToken")).toString(), QStringLiteral("tok-abc-123"));
    }
};

QTEST_MAIN(TestThemeHost)
#include "test_theme_host.moc"
