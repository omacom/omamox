#include "agent_chat_controller.h"
#include "desktop_item.h"
#include "omamox_controller.h"
#include "terminal_item.h"
#include "theme_manager.h"

#include <QQmlApplicationEngine>
#include <QQmlContext>
#include <QQmlError>
#include <QQuickItem>
#include <QQuickStyle>
#include <QQuickWindow>
#include <QTemporaryDir>
#include <QtTest/QtTest>

using namespace omamox;

class TestQmlSmoke : public QObject {
    Q_OBJECT

private slots:
    void loadsMainWindowOffscreenWithoutWarnings() {
        QQuickStyle::setStyle(QStringLiteral("Basic"));
        Q_INIT_RESOURCE(qml);
        qmlRegisterType<TerminalItem>("Omamox", 1, 0, "TerminalView");
        qmlRegisterType<DesktopItem>("Omamox", 1, 0, "DesktopView");

        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());

        ThemeManager theme;
        OmamoxController controller(tmp.filePath(QStringLiteral("hosts.json")), /*autoStartPolling=*/false);
        AgentChatController agentChat(/*autoDiscover=*/false);

        QQmlApplicationEngine engine;
        QList<QQmlError> warnings;
        QObject::connect(&engine, &QQmlApplicationEngine::warnings, &engine, [&](const QList<QQmlError>& w) {
            warnings.append(w);
        });

        engine.rootContext()->setContextProperty(QStringLiteral("Theme"), &theme);
        engine.rootContext()->setContextProperty(QStringLiteral("App"), &controller);
        engine.rootContext()->setContextProperty(QStringLiteral("AgentChat"), &agentChat);

        engine.load(QUrl(QStringLiteral("qrc:/Omamox/Main.qml")));

        if (!warnings.isEmpty()) {
            for (const auto& e : warnings) {
                qWarning() << "QML warning:" << e.toString();
            }
        }
        QVERIFY2(warnings.isEmpty(), "Expected zero QML warnings/errors");
        QCOMPARE(engine.rootObjects().size(), 1);

        auto* win = qobject_cast<QQuickWindow*>(engine.rootObjects().first());
        QVERIFY(win != nullptr);
        QCOMPARE(win->width(), 1280);
        QCOMPARE(win->height(), 820);

        // Verify live Omarchy theme update propagates reactively to QML ApplicationWindow
        QVERIFY(theme.loadFromColorsToml(QStringLiteral("background = \"#282828\"\nforeground = \"#ebdbb2\"\naccent = \"#fabd2f\"\n")));
        emit theme.themeChanged();
        QCoreApplication::processEvents();
        QCOMPARE(win->color(), QColor(QStringLiteral("#282828")));

        // Verify AgentChatDrawer renders with populated preview conversation and zero QML warnings
        QVariantMap vm;
        vm.insert(QStringLiteral("name"), QStringLiteral("dev-box"));
        vm.insert(QStringLiteral("state"), QStringLiteral("stopped"));
        vm.insert(QStringLiteral("preset"), QStringLiteral("medium"));
        vm.insert(QStringLiteral("vcpus"), 4);
        vm.insert(QStringLiteral("memory_mb"), 4096);
        controller.seedPreviewState({{QStringLiteral("cpu_cores"), 16}}, {vm}, QStringLiteral("dev-box"));
        agentChat.seedPreviewConversation(QStringLiteral("dev-box"));

        QObject* detailView = nullptr;
        for (QObject* obj : win->findChildren<QObject*>()) {
            if (obj->property("agentDrawerOpen").isValid()) {
                detailView = obj;
                break;
            }
        }
        QVERIFY(detailView != nullptr);
        QVERIFY(detailView->setProperty("agentDrawerOpen", true));
        QTest::qWait(50);
        std::function<QQuickItem*(QQuickItem*)> findMarkdownBody = [&](QQuickItem* item) -> QQuickItem* {
            if (!item) return nullptr;
            if (item->objectName() == QLatin1String("agentMarkdownBody")) return item;
            for (QQuickItem* child : item->childItems()) {
                if (QQuickItem* hit = findMarkdownBody(child)) return hit;
            }
            return nullptr;
        };
        QQuickItem* bodyEdit = findMarkdownBody(win->contentItem());
        QVERIFY(bodyEdit != nullptr);
        QVERIFY2(bodyEdit->implicitHeight() > 80.0,
                 qPrintable(QStringLiteral("Expected rendered Markdown body height > 80, got %1").arg(bodyEdit->implicitHeight())));

        // Verify Agent model dropdown opens at full height on the very first click
        // even when its model populated asynchronously while the drawer was hidden.
        std::function<QQuickItem*(QQuickItem*, const QString&)> findByName = [&](QQuickItem* item, const QString& name) -> QQuickItem* {
            if (!item) return nullptr;
            if (item->objectName() == name) return item;
            for (QQuickItem* child : item->childItems()) {
                if (QQuickItem* hit = findByName(child, name)) return hit;
            }
            return nullptr;
        };
        QQuickItem* modelCombo = findByName(win->contentItem(), QStringLiteral("agentModelCombo"));
        QVERIFY(modelCombo != nullptr);
        QVERIFY(modelCombo->property("count").toInt() >= 2);
        QObject* modelPopup = modelCombo->property("popup").value<QObject*>();
        QVERIFY(modelPopup != nullptr);
        QVERIFY(QMetaObject::invokeMethod(modelPopup, "open"));
        QTest::qWait(50);
        QVERIFY2(modelPopup->property("visible").toBool(), "Expected agent model popup to open on first attempt");
        QVERIFY2(modelPopup->property("height").toReal() >= 60.0,
                 qPrintable(QStringLiteral("Expected agent model popup height >= 60, got %1").arg(modelPopup->property("height").toReal())));
        QVERIFY(QMetaObject::invokeMethod(modelPopup, "close"));
        QTest::qWait(30);

        QVERIFY(detailView->setProperty("activeTab", 1));
        QCoreApplication::processEvents();

        // Opening a modal dialog over Screen must transfer focus to the dialog input
        // and keep it even when background VM telemetry refreshes.
        QObject* newVmDialog = nullptr;
        for (QObject* obj : win->findChildren<QObject*>()) {
            if (obj->property("sourceKind").isValid() && obj->property("initialFocusItem").isValid()) {
                newVmDialog = obj;
                break;
            }
        }
        QVERIFY(newVmDialog != nullptr);
        QVERIFY(QMetaObject::invokeMethod(newVmDialog, "openWithDefaults",
                                          Q_ARG(QVariant, QString()), Q_ARG(QVariant, QStringLiteral("base"))));
        QTest::qWait(160);
        auto* nameField = newVmDialog->property("initialFocusItem").value<QQuickItem*>();
        QVERIFY(nameField != nullptr);
        QVERIFY2(nameField->hasActiveFocus(), "Expected NewVmDialog Name field to have active focus over Screen");

        // Simulate a background VM state poll while the modal dialog is open
        vm.insert(QStringLiteral("state"), QStringLiteral("running"));
        controller.seedPreviewState({{QStringLiteral("cpu_cores"), 16}}, {vm}, QStringLiteral("dev-box"));
        QTest::qWait(30);
        QVERIFY2(nameField->hasActiveFocus(), "Expected NewVmDialog Name field to retain focus across VM poll updates");
        QVERIFY(QMetaObject::invokeMethod(newVmDialog, "close"));
        QTest::qWait(100);

        // Verify Shift+Escape inside DesktopView drops focus & emits shortcutsReleased cleanly
        QQuickItem* desktopView = findByName(win->contentItem(), QStringLiteral("desktopView"));
        QVERIFY(desktopView != nullptr);
        desktopView->forceActiveFocus();
        QCoreApplication::processEvents();
        QVERIFY(desktopView->hasActiveFocus());
        QSignalSpy releasedSpy(desktopView, SIGNAL(shortcutsReleased()));
        QKeyEvent shiftEsc(QEvent::KeyPress, Qt::Key_Escape, Qt::ShiftModifier);
        QCoreApplication::sendEvent(desktopView, &shiftEsc);
        QCOMPARE(releasedSpy.count(), 1);
        QVERIFY(!desktopView->hasActiveFocus());

        QVERIFY(detailView->setProperty("activeTab", 0));
        QCoreApplication::processEvents();
        QVERIFY2(warnings.isEmpty(), "Expected zero QML warnings after opening AgentChatDrawer and switching tabs");

        // Verify --templates startup option navigates to TemplatesView cleanly
        controller.setStartupOptions(false, QString(), QString(), /*openTemplates=*/true);
        QCoreApplication::processEvents();
        QCOMPARE(win->property("currentSection").toString(), QStringLiteral("templates"));
        QVERIFY(!controller.startupOpenTemplates());
        QVERIFY2(warnings.isEmpty(), "Expected zero QML warnings in TemplatesView");
    }
};

QTEST_MAIN(TestQmlSmoke)
#include "test_qml_smoke.moc"
