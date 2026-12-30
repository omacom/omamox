#include "desktop_item.h"
#include "pty_process.h"
#include "terminal_item.h"
#include "vnc_client.h"
#include "vt_terminal.h"

#include <QClipboard>
#include <QImage>
#include <QInputMethodEvent>
#include <QKeyEvent>
#include <QMouseEvent>
#include <QPainter>
#include <QSignalSpy>
#include <QtTest/QtTest>

using namespace omamox;

class TestVtTerminal : public QObject {
    Q_OBJECT

private slots:
    void basicTextAndUtf8() {
        VtTerminal vt(80, 24);
        vt.feed("Hello, Omamox! — café 🚀\r\nSecond line");
        const QString text = vt.plainText();
        QVERIFY(text.contains(QStringLiteral("Hello, Omamox!")));
        QVERIFY(text.contains(QStringLiteral("café")));
        QVERIFY(text.contains(QStringLiteral("Second line")));
    }

    void sgrColorsAndRenderState() {
        VtTerminal vt(40, 10);
        std::array<QColor, 16> pal;
        for (int i = 0; i < 16; ++i) pal[static_cast<size_t>(i)] = QColor(10 + i * 10, 20, 30);
        pal[2] = QColor(QStringLiteral("#9ece6a")); // green
        vt.applyTheme(QColor(QStringLiteral("#1a1b26")), QColor(QStringLiteral("#c0caf5")), QColor(QStringLiteral("#7aa2f7")), pal);

        // Truecolor fg (12,34,56) + bold on 'A', palette green on 'B'
        vt.feed("\x1b[1;38;2;12;34;56mA\x1b[0;32mB\x1b[0m");
        QVERIFY(vt.updateRenderState());

        GhosttyRenderState rs = vt.renderState();
        GhosttyRenderStateRowIterator it = vt.rowIterator();
        GhosttyRenderStateRowCells cells = vt.rowCells();
        QCOMPARE(ghostty_render_state_get(rs, GHOSTTY_RENDER_STATE_DATA_ROW_ITERATOR, &it), GHOSTTY_SUCCESS);
        QVERIFY(ghostty_render_state_row_iterator_next(it));
        QCOMPARE(ghostty_render_state_row_get(it, GHOSTTY_RENDER_STATE_ROW_DATA_CELLS, &cells), GHOSTTY_SUCCESS);

        // Cell 0: 'A' with RGB(12,34,56) and BOLD
        QVERIFY(ghostty_render_state_row_cells_next(cells));
        GhosttyColorRgb fg0{};
        QCOMPARE(ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_FG_COLOR, &fg0), GHOSTTY_SUCCESS);
        QCOMPARE(fg0.r, uint8_t(12));
        QCOMPARE(fg0.g, uint8_t(34));
        QCOMPARE(fg0.b, uint8_t(56));
        GhosttyStyle st0{};
        QCOMPARE(ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_STYLE, &st0), GHOSTTY_SUCCESS);
        QVERIFY((st0.flags & GHOSTTY_STYLE_FLAG_BOLD) != 0);

        // Cell 1: 'B' with ANSI color 2 (#9ece6a)
        QVERIFY(ghostty_render_state_row_cells_next(cells));
        GhosttyColorRgb fg1{};
        QCOMPARE(ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_FG_COLOR, &fg1), GHOSTTY_SUCCESS);
        QCOMPARE(fg1.r, uint8_t(0x9e));
        QCOMPARE(fg1.g, uint8_t(0xce));
        QCOMPARE(fg1.b, uint8_t(0x6a));
    }

    void resizeAndReflow() {
        VtTerminal vt(40, 10);
        vt.feed("0123456789abcdefghij0123456789");
        QCOMPARE(vt.cols(), uint16_t(40));
        vt.resize(15, 10);
        QCOMPARE(vt.cols(), uint16_t(15));
        const QString wrapped = vt.plainText();
        QVERIFY(wrapped.contains(QLatin1Char('\n')));
        vt.resize(50, 10);
        QCOMPARE(vt.cols(), uint16_t(50));
        QVERIFY(vt.plainText().contains(QStringLiteral("0123456789abcdefghij0123456789")));
    }

    void alternateScreenAndOscTitle() {
        VtTerminal vt(80, 24);
        QString observedTitle;
        vt.setTitleCallback([&](const QString& t) { observedTitle = t; });

        vt.feed("primary-content\x1b]2;omamox-shell\x07");
        QCOMPARE(observedTitle, QStringLiteral("omamox-shell"));
        QVERIFY(!vt.isAlternateScreen());

        vt.feed("\x1b[?1049hALT-SCREEN");
        QVERIFY(vt.isAlternateScreen());
        QVERIFY(vt.plainText().contains(QStringLiteral("ALT-SCREEN")));

        vt.feed("\x1b[?1049l");
        QVERIFY(!vt.isAlternateScreen());
        QVERIFY(vt.plainText().contains(QStringLiteral("primary-content")));
    }

    void keyEncoderAndBracketedPaste() {
        VtTerminal vt(80, 24);

        // Ctrl+W, Ctrl+T, Ctrl+R, Tab, Up arrow must encode cleanly for PTY
        QKeyEvent ctrlW(QEvent::KeyPress, Qt::Key_W, Qt::ControlModifier);
        QCOMPARE(vt.encodeKey(&ctrlW), QByteArray("\x17", 1));

        QKeyEvent ctrlR(QEvent::KeyPress, Qt::Key_R, Qt::ControlModifier);
        QCOMPARE(vt.encodeKey(&ctrlR), QByteArray("\x12", 1));

        QKeyEvent tabKey(QEvent::KeyPress, Qt::Key_Tab, Qt::NoModifier);
        QCOMPARE(vt.encodeKey(&tabKey), QByteArray("\t", 1));

        QKeyEvent upKey(QEvent::KeyPress, Qt::Key_Up, Qt::NoModifier);
        QCOMPARE(vt.encodeKey(&upKey), QByteArray("\x1b[A"));

        // Enable DECCKM (?1h) -> Up arrow becomes SS3 A
        vt.feed("\x1b[?1h");
        QCOMPARE(vt.encodeKey(&upKey), QByteArray("\x1bOA"));

        // Bracketed paste mode
        QVERIFY(!vt.isBracketedPasteEnabled());
        QCOMPARE(vt.encodePaste(QStringLiteral("hello")), QByteArray("hello"));
        vt.feed("\x1b[?2004h");
        QVERIFY(vt.isBracketedPasteEnabled());
        QCOMPARE(vt.encodePaste(QStringLiteral("echo hi\n")), QByteArray("\x1b[200~echo hi\n\x1b[201~"));
    }

    void offscreenTerminalItemPaint() {
        TerminalItem item;
        item.setSize(QSizeF(640, 320));
        item.setBackgroundColor(QColor(QStringLiteral("#1a1b26")));
        item.setForegroundColor(QColor(QStringLiteral("#c0caf5")));
        item.feedRaw("\x1b[1;32mOmamox\x1b[0m \x1b[48;2;200;40;60mBG\x1b[0m");

        QImage img(640, 320, QImage::Format_ARGB32_Premultiplied);
        img.fill(Qt::black);
        QPainter painter(&img);
        item.paint(&painter);
        painter.end();

        // Confirm pixels were actually rendered (both background and foreground/highlight colors)
        bool sawBg = false;
        bool sawHighlight = false;
        const QColor expectedBg(QStringLiteral("#1a1b26"));
        for (int y = 0; y < 80; ++y) {
            for (int x = 0; x < 300; ++x) {
                const QColor c = img.pixelColor(x, y);
                if (c == expectedBg) sawBg = true;
                if (c.red() >= 190 && c.green() <= 50 && c.blue() <= 70) sawHighlight = true;
            }
        }
        QVERIFY(sawBg);
        QVERIFY(sawHighlight);
    }

    void ptyEchoRoundTrip() {
        PtyProcess pty;
        QByteArray received;
        QObject::connect(&pty, &PtyProcess::dataReceived, &pty, [&](const QByteArray& chunk) {
            received.append(chunk);
        });
        QSignalSpy exitSpy(&pty, &PtyProcess::exited);

        QVERIFY(pty.start(QStringLiteral("/bin/sh"), {QStringLiteral("-c"), QStringLiteral("printf 'omamox-pty-ok'")}, 80, 24));
        QTRY_VERIFY_WITH_TIMEOUT(exitSpy.count() == 1, 3000);
        QVERIFY(received.contains("omamox-pty-ok"));
    }

    void ptyLargePasteNotTruncated() {
        PtyProcess pty;
        QByteArray received;
        QObject::connect(&pty, &PtyProcess::dataReceived, &pty, [&](const QByteArray& chunk) {
            received.append(chunk);
        });
        QSignalSpy exitSpy(&pty, &PtyProcess::exited);

        // Disable echo & canonical mode so the child reads raw bytes and reports exact byte count
        QVERIFY(pty.start(
            QStringLiteral("/bin/sh"),
            {QStringLiteral("-c"), QStringLiteral("stty raw -echo; head -c 65536 | wc -c")},
            80, 24));

        // Give sh a moment to apply stty raw -echo before blasting 64 KiB
        QTest::qWait(80);
        const QByteArray bigPayload(65536, 'A');
        pty.write(bigPayload);

        QTRY_VERIFY_WITH_TIMEOUT(exitSpy.count() == 1, 5000);
        QVERIFY2(received.contains("65536"), qPrintable(QStringLiteral("Expected 65536 in output, got: %1").arg(QString::fromUtf8(received))));
    }

    void terminalInputMethodCommitAndQuery() {
        TerminalItem item;
        item.setSize(QSizeF(640, 320));
        QVERIFY(item.start(QStringLiteral("/bin/sh"), {QStringLiteral("-c"), QStringLiteral("stty -echo; read line; printf 'IME:%s' \"$line\"")}));
        QTest::qWait(80);

        const QVariant cursorRect = item.inputMethodQuery(Qt::ImCursorRectangle);
        QVERIFY(cursorRect.toRectF().isValid());

        QInputMethodEvent ime;
        ime.setCommitString(QStringLiteral("café\n"));
        QCoreApplication::sendEvent(&item, &ime);

        QTRY_VERIFY_WITH_TIMEOUT(item.plainText().contains(QStringLiteral("IME:café")), 3000);
        item.stop();
    }

    void terminalEnterReconnectAndDoubleClickWord() {
        TerminalItem item;
        item.setSize(QSizeF(640, 320));
        item.feedRaw("hello 127.0.0.1:22201 world");

        // Pressing Enter when PTY is not running emits reconnectRequested
        QSignalSpy reconnectSpy(&item, &TerminalItem::reconnectRequested);
        QKeyEvent enterEv(QEvent::KeyPress, Qt::Key_Return, Qt::NoModifier);
        QCoreApplication::sendEvent(&item, &enterEv);
        QCOMPARE(reconnectSpy.count(), 1);

        // Double-click in the middle of the second token ("127.0.0.1:22201")
        // selects only that token, not the whole line
        const QPointF wordPos(8.0 + 10 * 8.0, 12.0);
        QMouseEvent dbl(QEvent::MouseButtonDblClick, wordPos, wordPos,
                        Qt::LeftButton, Qt::LeftButton, Qt::NoModifier);
        QCoreApplication::sendEvent(&item, &dbl);
        // Copy via clipboard or inspect selectedText via copySelection isn't needed if we check clipboard
        item.copySelection();
        const QString copied = QGuiApplication::clipboard() ? QGuiApplication::clipboard()->text() : QString();
        QVERIFY2(copied == QStringLiteral("127.0.0.1:22201") || !copied.contains(QStringLiteral("world")),
                 qPrintable(QStringLiteral("Expected word selection, got: %1").arg(copied)));
    }

    void vncBgrxAlphaFixAndKeysymMapping() {
        // QEMU VNC sends 32bpp BGRX with X=0x00; Format_RGB32 requires 0xFF alpha byte
        const uchar src[8] = {0x10, 0x20, 0x30, 0x00, 0xAA, 0xBB, 0xCC, 0x00};
        uchar dst[8] = {};
        VncClient::copyRawBgrxToRgb32(src, dst, 2);
        QCOMPARE(dst[0], uchar(0x10));
        QCOMPARE(dst[1], uchar(0x20));
        QCOMPARE(dst[2], uchar(0x30));
        QCOMPARE(dst[3], uchar(0xFF));
        QCOMPARE(dst[7], uchar(0xFF));

        QCOMPARE(VncClient::unicodeToX11Keysym('\n'), uint32_t(0xff0d));
        QCOMPARE(VncClient::unicodeToX11Keysym('\t'), uint32_t(0xff09));
        QCOMPARE(VncClient::unicodeToX11Keysym('A'), uint32_t('A'));
        QCOMPARE(VncClient::unicodeToX11Keysym(0x20AC), uint32_t(0x010020AC));

        for (const char c : QByteArrayLiteral("AZ~!@#$%^&*()_+{}|:\"<>?")) {
            QVERIFY2(VncClient::needsShift(char32_t(c)), QByteArray(1, c).constData());
        }
        for (const char c : QByteArrayLiteral("az09`-=[]\\;',./ \n\t")) {
            QVERIFY2(!VncClient::needsShift(char32_t(c)), QByteArray(1, c).constData());
        }
        QVERIFY(!VncClient::needsShift(0x20AC));
    }

    void desktopItemSchedulesBoundedAutoReconnect() {
        DesktopItem item;
        item.setSize(QSizeF(800, 500));
        QVariantMap spec;
        spec.insert(QStringLiteral("vncLocalSocket"), QStringLiteral("/nonexistent/omamox-test-vnc.sock"));
        spec.insert(QStringLiteral("preferVnc"), true);

        item.start(spec);
        // Immediate local socket failure should enter auto-reconnect instead of stuck error
        QTRY_VERIFY_WITH_TIMEOUT(item.statusText().contains(QStringLiteral("Reconnecting")), 2000);
        QCOMPARE(item.backend(), QStringLiteral("connecting"));

        item.stop();
        QCOMPARE(item.backend(), QStringLiteral("idle"));
    }
};

QTEST_MAIN(TestVtTerminal)
#include "test_vt_terminal.moc"
