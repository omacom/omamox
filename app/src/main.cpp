#include "agent_chat_controller.h"
#include "desktop_item.h"
#include "omamox_controller.h"
#include "terminal_item.h"
#include "theme_manager.h"

#include <QCommandLineOption>
#include <QCommandLineParser>
#include <QGuiApplication>
#include <QQmlApplicationEngine>
#include <QQmlContext>
#include <QQuickStyle>

int main(int argc, char* argv[]) {
    QGuiApplication app(argc, argv);
    app.setApplicationName(QStringLiteral("Omamox"));
    app.setOrganizationName(QStringLiteral("Omarchy"));
    app.setDesktopFileName(QStringLiteral("virtual-omarchy"));

    QCommandLineParser parser;
    parser.setApplicationDescription(QStringLiteral("Virtual Omarchy desktop manager"));
    parser.addHelpOption();
    QCommandLineOption newOpt(QStringLiteral("new"), QStringLiteral("Open the New VM dialog on startup."));
    QCommandLineOption vmOpt(QStringLiteral("vm"), QStringLiteral("Select a VM on startup."), QStringLiteral("name"));
    QCommandLineOption tabOpt(QStringLiteral("tab"), QStringLiteral("Initial VM tab (terminal or screen)."), QStringLiteral("tab"));
    parser.addOption(newOpt);
    parser.addOption(vmOpt);
    parser.addOption(tabOpt);
    parser.parse(app.arguments());
    if (parser.isSet(QStringLiteral("help"))) {
        parser.showHelp(0);
    }

    QQuickStyle::setStyle(QStringLiteral("Basic"));

    Q_INIT_RESOURCE(qml);
    qmlRegisterType<omamox::TerminalItem>("Omamox", 1, 0, "TerminalView");
    qmlRegisterType<omamox::DesktopItem>("Omamox", 1, 0, "DesktopView");

    omamox::ThemeManager theme;
    omamox::OmamoxController controller;
    controller.setStartupOptions(parser.isSet(newOpt), parser.value(vmOpt), parser.value(tabOpt));
    omamox::AgentChatController agentChat;

    QQmlApplicationEngine engine;
    engine.rootContext()->setContextProperty(QStringLiteral("Theme"), &theme);
    engine.rootContext()->setContextProperty(QStringLiteral("App"), &controller);
    engine.rootContext()->setContextProperty(QStringLiteral("AgentChat"), &agentChat);

    const QUrl url(QStringLiteral("qrc:/Omamox/Main.qml"));
    QObject::connect(
        &engine,
        &QQmlApplicationEngine::objectCreationFailed,
        &app,
        []() { QCoreApplication::exit(1); },
        Qt::QueuedConnection);

    engine.load(url);
    return app.exec();
}
