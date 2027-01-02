#pragma once

#include "pty_process.h"
#include "vt_terminal.h"

#include <QColor>
#include <QFont>
#include <QQuickPaintedItem>
#include <QString>
#include <QStringList>
#include <QVariantList>
#include <array>

namespace omamox {

class TerminalItem : public QQuickPaintedItem {
    Q_OBJECT
    Q_PROPERTY(QString fontFamily READ fontFamily WRITE setFontFamily NOTIFY appearanceChanged)
    Q_PROPERTY(int fontSize READ fontSize WRITE setFontSize NOTIFY appearanceChanged)
    Q_PROPERTY(QColor backgroundColor READ backgroundColor WRITE setBackgroundColor NOTIFY appearanceChanged)
    Q_PROPERTY(QColor foregroundColor READ foregroundColor WRITE setForegroundColor NOTIFY appearanceChanged)
    Q_PROPERTY(QColor cursorColor READ cursorColor WRITE setCursorColor NOTIFY appearanceChanged)
    Q_PROPERTY(QColor selectionColor READ selectionColor WRITE setSelectionColor NOTIFY appearanceChanged)
    Q_PROPERTY(QVariantList ansiPalette READ ansiPalette WRITE setAnsiPalette NOTIFY appearanceChanged)
    Q_PROPERTY(bool running READ isRunning NOTIFY runningChanged)
    Q_PROPERTY(bool hasOutput READ hasOutput NOTIFY hasOutputChanged)

public:
    explicit TerminalItem(QQuickItem* parent = nullptr);
    ~TerminalItem() override;

    QString fontFamily() const { return m_fontFamily; }
    void setFontFamily(const QString& family);

    int fontSize() const { return m_fontSize; }
    void setFontSize(int px);

    QColor backgroundColor() const { return m_bg; }
    void setBackgroundColor(const QColor& c);

    QColor foregroundColor() const { return m_fg; }
    void setForegroundColor(const QColor& c);

    QColor cursorColor() const { return m_cursor; }
    void setCursorColor(const QColor& c);

    QColor selectionColor() const { return m_selection; }
    void setSelectionColor(const QColor& c);

    QVariantList ansiPalette() const;
    void setAnsiPalette(const QVariantList& colors);

    bool isRunning() const { return m_pty.isRunning(); }
    bool hasOutput() const { return m_hasOutput; }

    Q_INVOKABLE bool start(const QString& program, const QStringList& args = {});
    Q_INVOKABLE void stop();
    Q_INVOKABLE void sendText(const QString& text);
    Q_INVOKABLE void writeStatusLine(const QString& line);
    Q_INVOKABLE void clear();
    Q_INVOKABLE void copySelection();
    Q_INVOKABLE void pasteClipboard();
    Q_INVOKABLE void zoomIn();
    Q_INVOKABLE void zoomOut();
    Q_INVOKABLE void zoomReset();

    // Direct VT feed for offscreen rendering tests
    void feedRaw(const QByteArray& bytes);
    QString plainText() const { return m_vt.plainText(); }

    void paint(QPainter* painter) override;
    QVariant inputMethodQuery(Qt::InputMethodQuery query) const override;

signals:
    void appearanceChanged();
    void runningChanged();
    void hasOutputChanged();
    void sessionExited(int exitCode);
    void reconnectRequested();

protected:
    bool event(QEvent* ev) override;
    void geometryChange(const QRectF& newGeometry, const QRectF& oldGeometry) override;
    void keyPressEvent(QKeyEvent* ev) override;
    void inputMethodEvent(QInputMethodEvent* ev) override;
    void mousePressEvent(QMouseEvent* ev) override;
    void mouseMoveEvent(QMouseEvent* ev) override;
    void mouseReleaseEvent(QMouseEvent* ev) override;
    void mouseDoubleClickEvent(QMouseEvent* ev) override;
    void wheelEvent(QWheelEvent* ev) override;
    void focusInEvent(QFocusEvent* ev) override;
    void focusOutEvent(QFocusEvent* ev) override;

private:
    void updateMetricsAndResize();
    void syncThemeToVt();
    void setHasOutput(bool v);
    void writeClipboardText(const QString& text);
    QPoint pixelToCell(const QPointF& pos) const;

    VtTerminal m_vt;
    PtyProcess m_pty;

    QString m_fontFamily = QStringLiteral("monospace");
    int m_fontSize = 13;
    QFont m_font;
    qreal m_cellWidth = 8.0;
    qreal m_cellHeight = 16.0;
    qreal m_ascent = 12.0;
    qreal m_padX = 8.0;
    qreal m_padY = 6.0;

    QColor m_bg{QStringLiteral("#1a1b26")};
    QColor m_fg{QStringLiteral("#c0caf5")};
    QColor m_cursor{QStringLiteral("#7aa2f7")};
    QColor m_selection{QStringLiteral("#33467c")};
    std::array<QColor, 16> m_ansiPalette;

    bool m_hasOutput = false;
    bool m_selecting = false;
    QPoint m_selStart;
    int m_wheelAccumY = 0;
};

} // namespace omamox
