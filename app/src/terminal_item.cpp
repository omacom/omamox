#include "terminal_item.h"

#include <QClipboard>
#include <QCursor>
#include <QFontMetricsF>
#include <QGuiApplication>
#include <QInputMethodEvent>
#include <QPainter>
#include <algorithm>
#include <cmath>

namespace omamox {

namespace {

constexpr int kDefaultFontSize = 13;
constexpr int kMinFontSize = 9;
constexpr int kMaxFontSize = 28;

QColor fromGhosttyRgb(const GhosttyColorRgb& c) {
    return QColor(c.r, c.g, c.b);
}

} // namespace

TerminalItem::TerminalItem(QQuickItem* parent)
    : QQuickPaintedItem(parent)
    , m_vt(80, 24) {
    setFlag(ItemAcceptsInputMethod, true);
    setActiveFocusOnTab(true);
    setAcceptedMouseButtons(Qt::LeftButton | Qt::MiddleButton | Qt::RightButton);
    setCursor(Qt::IBeamCursor);
    setOpaquePainting(true);

    m_ansiPalette = {
        QColor(QStringLiteral("#15161e")), QColor(QStringLiteral("#f7768e")),
        QColor(QStringLiteral("#9ece6a")), QColor(QStringLiteral("#e0af68")),
        QColor(QStringLiteral("#7aa2f7")), QColor(QStringLiteral("#bb9af7")),
        QColor(QStringLiteral("#7dcfff")), QColor(QStringLiteral("#a9b1d6")),
        QColor(QStringLiteral("#414868")), QColor(QStringLiteral("#f7768e")),
        QColor(QStringLiteral("#9ece6a")), QColor(QStringLiteral("#e0af68")),
        QColor(QStringLiteral("#7aa2f7")), QColor(QStringLiteral("#bb9af7")),
        QColor(QStringLiteral("#7dcfff")), QColor(QStringLiteral("#c0caf5")),
    };

    m_vt.setWritePtyCallback([this](const QByteArray& reply) {
        m_pty.write(reply);
    });

    connect(&m_pty, &PtyProcess::dataReceived, this, [this](const QByteArray& data) {
        m_vt.feed(data);
        if (!data.isEmpty()) {
            setHasOutput(true);
        }
        update();
    });

    connect(&m_pty, &PtyProcess::exited, this, [this](int code) {
        emit runningChanged();
        emit sessionExited(code);
        update();
    });

    syncThemeToVt();
    updateMetricsAndResize();
}

TerminalItem::~TerminalItem() {
    m_pty.stop();
}

void TerminalItem::setFontFamily(const QString& family) {
    if (m_fontFamily == family || family.trimmed().isEmpty()) return;
    m_fontFamily = family;
    updateMetricsAndResize();
    emit appearanceChanged();
    update();
}

void TerminalItem::setFontSize(int px) {
    px = qBound(kMinFontSize, px, kMaxFontSize);
    if (m_fontSize == px) return;
    m_fontSize = px;
    updateMetricsAndResize();
    emit appearanceChanged();
    update();
}

void TerminalItem::setBackgroundColor(const QColor& c) {
    if (!c.isValid() || m_bg == c) return;
    m_bg = c;
    syncThemeToVt();
    emit appearanceChanged();
    update();
}

void TerminalItem::setForegroundColor(const QColor& c) {
    if (!c.isValid() || m_fg == c) return;
    m_fg = c;
    syncThemeToVt();
    emit appearanceChanged();
    update();
}

void TerminalItem::setCursorColor(const QColor& c) {
    if (!c.isValid() || m_cursor == c) return;
    m_cursor = c;
    syncThemeToVt();
    emit appearanceChanged();
    update();
}

void TerminalItem::setSelectionColor(const QColor& c) {
    if (!c.isValid() || m_selection == c) return;
    m_selection = c;
    emit appearanceChanged();
    update();
}

QVariantList TerminalItem::ansiPalette() const {
    QVariantList out;
    out.reserve(16);
    for (const QColor& c : m_ansiPalette) {
        out.append(c);
    }
    return out;
}

void TerminalItem::setAnsiPalette(const QVariantList& colors) {
    if (colors.size() < 16) return;
    bool changed = false;
    for (int i = 0; i < 16; ++i) {
        const QColor c = colors.at(i).value<QColor>();
        if (c.isValid() && m_ansiPalette[static_cast<size_t>(i)] != c) {
            m_ansiPalette[static_cast<size_t>(i)] = c;
            changed = true;
        }
    }
    if (changed) {
        syncThemeToVt();
        emit appearanceChanged();
        update();
    }
}

void TerminalItem::syncThemeToVt() {
    m_vt.applyTheme(m_bg, m_fg, m_cursor, m_ansiPalette);
}

void TerminalItem::updateMetricsAndResize() {
    m_font = QFont(m_fontFamily);
    m_font.setPixelSize(m_fontSize);
    m_font.setStyleHint(QFont::Monospace);
    m_font.setFixedPitch(true);

    const QFontMetricsF fm(m_font);
    m_cellWidth = std::max<qreal>(6.0, std::ceil(fm.horizontalAdvance(QLatin1Char('M'))));
    m_cellHeight = std::max<qreal>(10.0, std::ceil(fm.height() + 2.0));
    m_ascent = std::ceil(fm.ascent() + 1.0);

    const qreal availW = std::max<qreal>(m_cellWidth, width() - 2.0 * m_padX);
    const qreal availH = std::max<qreal>(m_cellHeight, height() - 2.0 * m_padY);
    const uint16_t newCols = static_cast<uint16_t>(qBound(20, static_cast<int>(availW / m_cellWidth), 500));
    const uint16_t newRows = static_cast<uint16_t>(qBound(5, static_cast<int>(availH / m_cellHeight), 200));

    m_vt.resize(newCols, newRows,
                static_cast<uint32_t>(m_cellWidth),
                static_cast<uint32_t>(m_cellHeight));
    if (m_pty.isRunning()) {
        m_pty.resize(newCols, newRows);
    }
}

void TerminalItem::setHasOutput(bool v) {
    if (m_hasOutput != v) {
        m_hasOutput = v;
        emit hasOutputChanged();
    }
}

bool TerminalItem::start(const QString& program, const QStringList& args) {
    m_wheelAccumY = 0;
    updateMetricsAndResize();
    m_vt.reset();
    syncThemeToVt();
    setHasOutput(false);
    const bool ok = m_pty.start(program, args, m_vt.cols(), m_vt.rows());
    emit runningChanged();
    if (!ok) {
        writeStatusLine(QStringLiteral("\x1b[1;31mFailed to spawn %1\x1b[0m").arg(program));
    }
    update();
    return ok;
}

void TerminalItem::stop() {
    setHasOutput(false);
    if (m_pty.isRunning()) {
        m_pty.stop();
        emit runningChanged();
    }
}

void TerminalItem::sendText(const QString& text) {
    if (text.isEmpty() || !m_pty.isRunning()) return;
    m_vt.scrollToBottom();
    m_pty.write(text.toUtf8());
}

void TerminalItem::writeStatusLine(const QString& line) {
    const QByteArray bytes = (line + QStringLiteral("\r\n")).toUtf8();
    m_vt.feed(bytes);
    if (!line.isEmpty()) {
        setHasOutput(true);
    }
    update();
}

void TerminalItem::clear() {
    m_vt.reset();
    syncThemeToVt();
    setHasOutput(false);
    update();
}

void TerminalItem::copySelection() {
    const QString text = m_vt.selectedText();
    if (!text.isEmpty()) {
        if (auto* cb = QGuiApplication::clipboard()) {
            cb->setText(text);
        }
    }
}

void TerminalItem::writeClipboardText(const QString& text) {
    if (!m_pty.isRunning() || text.isEmpty()) return;
    const QByteArray encoded = m_vt.encodePaste(text);
    if (!encoded.isEmpty()) {
        m_vt.scrollToBottom();
        m_pty.write(encoded);
    }
}

void TerminalItem::pasteClipboard() {
    auto* cb = QGuiApplication::clipboard();
    if (!cb) return;
    writeClipboardText(cb->text());
}

void TerminalItem::zoomIn() {
    setFontSize(m_fontSize + 1);
}

void TerminalItem::zoomOut() {
    setFontSize(m_fontSize - 1);
}

void TerminalItem::zoomReset() {
    setFontSize(kDefaultFontSize);
}

void TerminalItem::feedRaw(const QByteArray& bytes) {
    m_vt.feed(bytes);
    update();
}

void TerminalItem::geometryChange(const QRectF& newGeometry, const QRectF& oldGeometry) {
    QQuickPaintedItem::geometryChange(newGeometry, oldGeometry);
    if (newGeometry.size() != oldGeometry.size()) {
        updateMetricsAndResize();
        update();
    }
}

bool TerminalItem::event(QEvent* ev) {
    // Intercept Tab/Backtab before Qt Quick focus traversal steals it from the terminal
    if (ev->type() == QEvent::KeyPress && m_pty.isRunning()) {
        auto* ke = static_cast<QKeyEvent*>(ev);
        if (ke->key() == Qt::Key_Tab || ke->key() == Qt::Key_Backtab) {
            keyPressEvent(ke);
            return ke->isAccepted();
        }
    }
    return QQuickPaintedItem::event(ev);
}

void TerminalItem::keyPressEvent(QKeyEvent* ev) {
    const Qt::KeyboardModifiers mods = ev->modifiers();
    const bool ctrl = (mods & Qt::ControlModifier) != 0;
    const bool shift = (mods & Qt::ShiftModifier) != 0;
    const bool alt = (mods & Qt::AltModifier) != 0;

    // Terminal-local shortcuts (standard Linux terminal emulator conventions)
    if (ctrl && shift && !alt) {
        if (ev->key() == Qt::Key_C) {
            copySelection();
            ev->accept();
            return;
        }
        if (ev->key() == Qt::Key_V) {
            pasteClipboard();
            ev->accept();
            return;
        }
    }
    if (ctrl && !shift && !alt && ev->key() == Qt::Key_Insert) {
        copySelection();
        ev->accept();
        return;
    }
    if (shift && !ctrl && !alt && ev->key() == Qt::Key_Insert) {
        pasteClipboard();
        ev->accept();
        return;
    }

    if (ctrl && !alt) {
        if (ev->key() == Qt::Key_Plus || ev->key() == Qt::Key_Equal) {
            zoomIn();
            ev->accept();
            return;
        }
        if (ev->key() == Qt::Key_Minus) {
            zoomOut();
            ev->accept();
            return;
        }
        if (ev->key() == Qt::Key_0) {
            zoomReset();
            ev->accept();
            return;
        }
    }

    if (shift && !ctrl && !alt) {
        if (ev->key() == Qt::Key_PageUp) {
            m_vt.scrollDelta(-std::max<intptr_t>(1, m_vt.rows() / 2));
            update();
            ev->accept();
            return;
        }
        if (ev->key() == Qt::Key_PageDown) {
            m_vt.scrollDelta(std::max<intptr_t>(1, m_vt.rows() / 2));
            update();
            ev->accept();
            return;
        }
    }

    if (!m_pty.isRunning()) {
        if (!ctrl && !alt && !shift && (ev->key() == Qt::Key_Return || ev->key() == Qt::Key_Enter)) {
            emit reconnectRequested();
            ev->accept();
            return;
        }
        ev->ignore();
        return;
    }

    const QByteArray encoded = m_vt.encodeKey(ev);
    if (encoded.isEmpty()) {
        ev->ignore();
        return;
    }
    m_vt.clearSelection();
    m_vt.scrollToBottom();
    m_pty.write(encoded);
    update();
    ev->accept();
}

void TerminalItem::inputMethodEvent(QInputMethodEvent* ev) {
    if (!ev) return;
    const QString commit = ev->commitString();
    if (!commit.isEmpty() && m_pty.isRunning()) {
        m_vt.clearSelection();
        m_vt.scrollToBottom();
        m_pty.write(commit.toUtf8());
        update();
    }
    ev->accept();
}

QVariant TerminalItem::inputMethodQuery(Qt::InputMethodQuery query) const {
    if (query == Qt::ImCursorRectangle) {
        GhosttyRenderStateCursor cur = GHOSTTY_INIT_SIZED(GhosttyRenderStateCursor);
        if (ghostty_render_state_get(m_vt.renderState(), GHOSTTY_RENDER_STATE_DATA_CURSOR, &cur) == GHOSTTY_SUCCESS &&
            cur.viewport_has_value) {
            return QRectF(
                m_padX + cur.viewport_x * m_cellWidth,
                m_padY + cur.viewport_y * m_cellHeight,
                m_cellWidth,
                m_cellHeight);
        }
        return QRectF(m_padX, m_padY, m_cellWidth, m_cellHeight);
    }
    if (query == Qt::ImEnabled) {
        return m_pty.isRunning();
    }
    return QQuickPaintedItem::inputMethodQuery(query);
}

QPoint TerminalItem::pixelToCell(const QPointF& pos) const {
    const int col = qBound(0, static_cast<int>((pos.x() - m_padX) / m_cellWidth), std::max(0, static_cast<int>(m_vt.cols()) - 1));
    const int row = qBound(0, static_cast<int>((pos.y() - m_padY) / m_cellHeight), std::max(0, static_cast<int>(m_vt.rows()) - 1));
    return QPoint(col, row);
}

void TerminalItem::mousePressEvent(QMouseEvent* ev) {
    forceActiveFocus();
    if (ev->button() == Qt::LeftButton) {
        m_selecting = true;
        m_selStart = pixelToCell(ev->position());
        m_vt.clearSelection();
        update();
        ev->accept();
        return;
    }
    if (ev->button() == Qt::MiddleButton) {
        if (auto* cb = QGuiApplication::clipboard()) {
            QString text = cb->supportsSelection() ? cb->text(QClipboard::Selection) : QString();
            if (text.isEmpty()) text = cb->text(QClipboard::Clipboard);
            writeClipboardText(text);
        }
        ev->accept();
        return;
    }
    QQuickPaintedItem::mousePressEvent(ev);
}

void TerminalItem::mouseMoveEvent(QMouseEvent* ev) {
    if (m_selecting && (ev->buttons() & Qt::LeftButton)) {
        const QPoint cur = pixelToCell(ev->position());
        m_vt.setViewportSelection(
            static_cast<uint16_t>(m_selStart.x()), static_cast<uint32_t>(m_selStart.y()),
            static_cast<uint16_t>(cur.x()), static_cast<uint32_t>(cur.y()));
        update();
        ev->accept();
        return;
    }
    QQuickPaintedItem::mouseMoveEvent(ev);
}

void TerminalItem::mouseReleaseEvent(QMouseEvent* ev) {
    if (ev->button() == Qt::LeftButton && m_selecting) {
        m_selecting = false;
        ev->accept();
        return;
    }
    QQuickPaintedItem::mouseReleaseEvent(ev);
}

void TerminalItem::mouseDoubleClickEvent(QMouseEvent* ev) {
    if (ev->button() == Qt::LeftButton) {
        forceActiveFocus();
        const QPoint cell = pixelToCell(ev->position());
        const int maxCol = std::max(0, static_cast<int>(m_vt.cols()) - 1);
        int startCol = cell.x();
        int endCol = cell.x();

        // Extract visible row cells to select the word under cursor cleanly
        if (m_vt.updateRenderState()) {
            GhosttyRenderStateRowIterator rowIter = m_vt.rowIterator();
            GhosttyRenderStateRowCells cells = m_vt.rowCells();
            if (ghostty_render_state_get(m_vt.renderState(), GHOSTTY_RENDER_STATE_DATA_ROW_ITERATOR, &rowIter) == GHOSTTY_SUCCESS) {
                int r = 0;
                while (ghostty_render_state_row_iterator_next(rowIter)) {
                    if (r == cell.y()) {
                        if (ghostty_render_state_row_get(rowIter, GHOSTTY_RENDER_STATE_ROW_DATA_CELLS, &cells) == GHOSTTY_SUCCESS) {
                            QVector<QChar> rowChars(maxCol + 1, QLatin1Char(' '));
                            int c = 0;
                            uint8_t utf8Buf[32];
                            while (ghostty_render_state_row_cells_next(cells) && c <= maxCol) {
                                GhosttyBuffer gBuf{utf8Buf, sizeof(utf8Buf), 0};
                                if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_GRAPHEMES_UTF8, &gBuf) == GHOSTTY_SUCCESS && gBuf.len > 0) {
                                    const QString g = QString::fromUtf8(reinterpret_cast<const char*>(utf8Buf), static_cast<qsizetype>(gBuf.len));
                                    if (!g.isEmpty()) rowChars[c] = g.at(0);
                                }
                                ++c;
                            }
                            auto isWordChar = [](QChar ch) {
                                return ch.isLetterOrNumber() || ch == QLatin1Char('_') || ch == QLatin1Char('-') ||
                                       ch == QLatin1Char('.') || ch == QLatin1Char('/') || ch == QLatin1Char(':') ||
                                       ch == QLatin1Char('~') || ch == QLatin1Char('@');
                            };
                            const bool targetWord = isWordChar(rowChars[cell.x()]);
                            const bool targetSpace = rowChars[cell.x()].isSpace();
                            auto matches = [&](QChar ch) {
                                if (targetWord) return isWordChar(ch);
                                if (targetSpace) return ch.isSpace();
                                return !ch.isSpace() && !isWordChar(ch);
                            };
                            while (startCol > 0 && matches(rowChars[startCol - 1])) --startCol;
                            while (endCol < maxCol && matches(rowChars[endCol + 1])) ++endCol;
                        }
                        break;
                    }
                    ++r;
                }
            }
            m_vt.cleanRenderState();
        }

        m_vt.setViewportSelection(
            static_cast<uint16_t>(startCol), static_cast<uint32_t>(cell.y()),
            static_cast<uint16_t>(endCol), static_cast<uint32_t>(cell.y()));
        update();
        ev->accept();
        return;
    }
    QQuickPaintedItem::mouseDoubleClickEvent(ev);
}

void TerminalItem::wheelEvent(QWheelEvent* ev) {
    const int deltaY = ev->angleDelta().y();
    if (deltaY == 0) {
        ev->ignore();
        return;
    }
    if ((m_wheelAccumY > 0 && deltaY < 0) || (m_wheelAccumY < 0 && deltaY > 0)) {
        m_wheelAccumY = 0;
    }
    m_wheelAccumY += deltaY;
    const int notches = m_wheelAccumY / 120;
    if (notches == 0) {
        ev->accept();
        return;
    }
    m_wheelAccumY -= notches * 120;

    const int lines = std::abs(notches) * 3;
    if (m_vt.isAlternateScreen() && m_pty.isRunning()) {
        QKeyEvent keyEv(QEvent::KeyPress, notches > 0 ? Qt::Key_Up : Qt::Key_Down, Qt::NoModifier);
        const QByteArray seq = m_vt.encodeKey(&keyEv);
        if (!seq.isEmpty()) {
            for (int i = 0; i < lines; ++i) {
                m_pty.write(seq);
            }
        }
    } else {
        m_vt.scrollDelta(notches > 0 ? -lines : lines);
        update();
    }
    ev->accept();
}

void TerminalItem::focusInEvent(QFocusEvent* ev) {
    QQuickPaintedItem::focusInEvent(ev);
    update();
}

void TerminalItem::focusOutEvent(QFocusEvent* ev) {
    QQuickPaintedItem::focusOutEvent(ev);
    update();
}

void TerminalItem::paint(QPainter* painter) {
    if (!painter) return;

    m_vt.updateRenderState();
    GhosttyRenderState rs = m_vt.renderState();

    GhosttyRenderStateColors colors = GHOSTTY_INIT_SIZED(GhosttyRenderStateColors);
    QColor defaultBg = m_bg;
    QColor defaultFg = m_fg;
    QColor cursorCol = m_cursor;
    if (ghostty_render_state_get(rs, GHOSTTY_RENDER_STATE_DATA_COLORS, &colors) == GHOSTTY_SUCCESS) {
        defaultBg = fromGhosttyRgb(colors.background);
        defaultFg = fromGhosttyRgb(colors.foreground);
        if (colors.cursor_has_value) {
            cursorCol = fromGhosttyRgb(colors.cursor);
        }
    }

    painter->fillRect(boundingRect(), defaultBg);
    painter->setRenderHint(QPainter::TextAntialiasing, true);

    GhosttyRenderStateRowIterator rowIter = m_vt.rowIterator();
    GhosttyRenderStateRowCells cells = m_vt.rowCells();
    if (ghostty_render_state_get(rs, GHOSTTY_RENDER_STATE_DATA_ROW_ITERATOR, &rowIter) != GHOSTTY_SUCCESS) {
        return;
    }

    QFont normalFont = m_font;
    QFont boldFont = m_font;
    boldFont.setBold(true);
    QFont italicFont = m_font;
    italicFont.setItalic(true);
    QFont boldItalicFont = m_font;
    boldItalicFont.setBold(true);
    boldItalicFont.setItalic(true);

    uint8_t utf8Buf[64];
    int rowIdx = 0;
    while (ghostty_render_state_row_iterator_next(rowIter)) {
        const qreal y = m_padY + rowIdx * m_cellHeight;

        GhosttyRenderStateRowSelection rowSel = GHOSTTY_INIT_SIZED(GhosttyRenderStateRowSelection);
        const bool hasRowSel = (ghostty_render_state_row_get(rowIter, GHOSTTY_RENDER_STATE_ROW_DATA_SELECTION, &rowSel) == GHOSTTY_SUCCESS);

        if (ghostty_render_state_row_get(rowIter, GHOSTTY_RENDER_STATE_ROW_DATA_CELLS, &cells) != GHOSTTY_SUCCESS) {
            ++rowIdx;
            continue;
        }

        int colIdx = 0;
        while (ghostty_render_state_row_cells_next(cells)) {
            GhosttyCell rawCell = 0;
            GhosttyCellWide wide = GHOSTTY_CELL_WIDE_NARROW;
            if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_RAW, &rawCell) == GHOSTTY_SUCCESS) {
                ghostty_cell_get(rawCell, GHOSTTY_CELL_DATA_WIDE, &wide);
            }
            if (wide == GHOSTTY_CELL_WIDE_SPACER_TAIL) {
                ++colIdx;
                continue;
            }
            const int spanCols = (wide == GHOSTTY_CELL_WIDE_WIDE) ? 2 : 1;
            const qreal x = m_padX + colIdx * m_cellWidth;
            const qreal cellW = m_cellWidth * spanCols;

            GhosttyStyle style{};
            ghostty_style_default(&style);
            bool hasStyling = false;
            ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_HAS_STYLING, &hasStyling);
            if (hasStyling) {
                ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_STYLE, &style);
            }

            QColor cellBg = defaultBg;
            bool explicitBg = false;
            GhosttyColorRgb gBg{};
            if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_BG_COLOR, &gBg) == GHOSTTY_SUCCESS) {
                cellBg = fromGhosttyRgb(gBg);
                explicitBg = true;
            }

            QColor cellFg = defaultFg;
            GhosttyColorRgb gFg{};
            if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_FG_COLOR, &gFg) == GHOSTTY_SUCCESS) {
                cellFg = fromGhosttyRgb(gFg);
            }

            if (style.flags & GHOSTTY_STYLE_FLAG_INVERSE) {
                std::swap(cellFg, cellBg);
                explicitBg = true;
            }

            const bool selected = hasRowSel && colIdx >= rowSel.start_x && colIdx <= rowSel.end_x;
            if (selected) {
                cellBg = m_selection;
                explicitBg = true;
            }

            if (explicitBg && cellBg != defaultBg) {
                painter->fillRect(QRectF(x, y, cellW + 0.5, m_cellHeight + 0.5), cellBg);
            }

            if (!(style.flags & GHOSTTY_STYLE_FLAG_INVISIBLE)) {
                GhosttyBuffer gBuf{utf8Buf, sizeof(utf8Buf), 0};
                const GhosttyResult textRes = ghostty_render_state_row_cells_get(
                    cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_GRAPHEMES_UTF8, &gBuf);

                QString grapheme;
                if (textRes == GHOSTTY_SUCCESS && gBuf.len > 0) {
                    grapheme = QString::fromUtf8(reinterpret_cast<const char*>(utf8Buf), static_cast<qsizetype>(gBuf.len));
                } else if (textRes == GHOSTTY_OUT_OF_SPACE && gBuf.len > 0) {
                    QByteArray dyn(static_cast<qsizetype>(gBuf.len), Qt::Uninitialized);
                    GhosttyBuffer dynBuf{reinterpret_cast<uint8_t*>(dyn.data()), static_cast<size_t>(dyn.size()), 0};
                    if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_GRAPHEMES_UTF8, &dynBuf) == GHOSTTY_SUCCESS) {
                        grapheme = QString::fromUtf8(dyn.constData(), static_cast<qsizetype>(dynBuf.len));
                    }
                }

                if (!grapheme.isEmpty() && grapheme != QLatin1String(" ")) {
                    const bool bold = (style.flags & GHOSTTY_STYLE_FLAG_BOLD) != 0;
                    const bool italic = (style.flags & GHOSTTY_STYLE_FLAG_ITALIC) != 0;
                    if (bold && italic) painter->setFont(boldItalicFont);
                    else if (bold) painter->setFont(boldFont);
                    else if (italic) painter->setFont(italicFont);
                    else painter->setFont(normalFont);

                    QColor drawFg = cellFg;
                    if (style.flags & GHOSTTY_STYLE_FLAG_FAINT) {
                        drawFg.setAlphaF(0.6);
                    }
                    painter->setPen(drawFg);
                    painter->drawText(QPointF(x, y + m_ascent), grapheme);
                }

                if (GHOSTTY_STYLE_UNDERLINE(style) != GHOSTTY_SGR_UNDERLINE_NONE) {
                    painter->setPen(QPen(cellFg, 1.0));
                    const qreal ulY = y + m_ascent + 2.0;
                    painter->drawLine(QPointF(x, ulY), QPointF(x + cellW, ulY));
                }
                if (style.flags & GHOSTTY_STYLE_FLAG_STRIKETHROUGH) {
                    painter->setPen(QPen(cellFg, 1.0));
                    const qreal stY = y + m_cellHeight * 0.5;
                    painter->drawLine(QPointF(x, stY), QPointF(x + cellW, stY));
                }
            }

            ++colIdx;
        }
        ++rowIdx;
    }

    // Draw cursor
    GhosttyRenderStateCursor cur = GHOSTTY_INIT_SIZED(GhosttyRenderStateCursor);
    if (ghostty_render_state_get(rs, GHOSTTY_RENDER_STATE_DATA_CURSOR, &cur) == GHOSTTY_SUCCESS &&
        cur.visible && cur.viewport_has_value) {
        const qreal cx = m_padX + cur.viewport_x * m_cellWidth;
        const qreal cy = m_padY + cur.viewport_y * m_cellHeight;
        const QRectF curRect(cx, cy, m_cellWidth, m_cellHeight);

        if (!hasActiveFocus() || cur.visual_style == GHOSTTY_CURSOR_STYLE_BLOCK_HOLLOW) {
            painter->setPen(QPen(cursorCol, 1.2));
            painter->setBrush(Qt::NoBrush);
            painter->drawRect(curRect.adjusted(0.5, 0.5, -0.5, -0.5));
        } else if (cur.visual_style == GHOSTTY_CURSOR_STYLE_BAR) {
            painter->fillRect(QRectF(cx, cy, 2.0, m_cellHeight), cursorCol);
        } else if (cur.visual_style == GHOSTTY_CURSOR_STYLE_UNDERLINE) {
            painter->fillRect(QRectF(cx, cy + m_cellHeight - 2.0, m_cellWidth, 2.0), cursorCol);
        } else {
            QColor block = cursorCol;
            block.setAlphaF(0.75);
            painter->fillRect(curRect, block);
        }
    }

    // Subtle scrollback indicator when scrolled up
    const GhosttyTerminalScrollbar sb = m_vt.scrollbar();
    if (sb.total > sb.len && sb.total > 0) {
        const qreal trackH = std::max<qreal>(20.0, height() - 12.0);
        const qreal thumbH = std::max<qreal>(24.0, trackH * (static_cast<qreal>(sb.len) / static_cast<qreal>(sb.total)));
        const qreal maxOffset = static_cast<qreal>(sb.total - sb.len);
        const qreal ratio = maxOffset > 0 ? (static_cast<qreal>(sb.offset) / maxOffset) : 1.0;
        const qreal thumbY = 6.0 + ratio * (trackH - thumbH);
        QColor thumbCol = defaultFg;
        thumbCol.setAlphaF(ratio < 0.999 ? 0.38 : 0.14);
        painter->setPen(Qt::NoPen);
        painter->setBrush(thumbCol);
        painter->drawRoundedRect(QRectF(width() - 6.0, thumbY, 3.5, thumbH), 2.0, 2.0);
    }

    m_vt.cleanRenderState();
}

} // namespace omamox
