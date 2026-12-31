#pragma once

#include <QColor>
#include <QFileSystemWatcher>
#include <QObject>
#include <QString>
#include <QTimer>
#include <QVariantList>
#include <array>

namespace omamox {

class ThemeManager : public QObject {
    Q_OBJECT
    Q_PROPERTY(QColor background READ background NOTIFY themeChanged)
    Q_PROPERTY(QColor surface READ surface NOTIFY themeChanged)
    Q_PROPERTY(QColor surfaceAlt READ surfaceAlt NOTIFY themeChanged)
    Q_PROPERTY(QColor surfaceHover READ surfaceHover NOTIFY themeChanged)
    Q_PROPERTY(QColor border READ border NOTIFY themeChanged)
    Q_PROPERTY(QColor borderStrong READ borderStrong NOTIFY themeChanged)
    Q_PROPERTY(QColor foreground READ foreground NOTIFY themeChanged)
    Q_PROPERTY(QColor muted READ muted NOTIFY themeChanged)
    Q_PROPERTY(QColor accent READ accent NOTIFY themeChanged)
    Q_PROPERTY(QColor onAccent READ onAccent NOTIFY themeChanged)
    Q_PROPERTY(QColor green READ green NOTIFY themeChanged)
    Q_PROPERTY(QColor yellow READ yellow NOTIFY themeChanged)
    Q_PROPERTY(QColor red READ red NOTIFY themeChanged)
    Q_PROPERTY(QColor blue READ blue NOTIFY themeChanged)
    Q_PROPERTY(QColor cyan READ cyan NOTIFY themeChanged)
    Q_PROPERTY(QColor magenta READ magenta NOTIFY themeChanged)
    Q_PROPERTY(bool isLight READ isLight NOTIFY themeChanged)
    Q_PROPERTY(QString monoFont READ monoFont NOTIFY themeChanged)
    Q_PROPERTY(QString uiFont READ uiFont NOTIFY themeChanged)
    Q_PROPERTY(QVariantList ansiPalette READ ansiPaletteVariant NOTIFY themeChanged)

public:
    explicit ThemeManager(QObject* parent = nullptr, const QString& currentDirOverride = QString());

    QColor background() const { return m_background; }
    QColor surface() const { return m_surface; }
    QColor surfaceAlt() const { return m_surfaceAlt; }
    QColor surfaceHover() const { return m_surfaceHover; }
    QColor border() const { return m_border; }
    QColor borderStrong() const { return m_borderStrong; }
    QColor foreground() const { return m_foreground; }
    QColor muted() const { return m_muted; }
    QColor accent() const { return m_accent; }
    QColor onAccent() const { return m_onAccent; }
    QColor green() const { return m_green; }
    QColor yellow() const { return m_yellow; }
    QColor red() const { return m_red; }
    QColor blue() const { return m_blue; }
    QColor cyan() const { return m_cyan; }
    QColor magenta() const { return m_magenta; }
    bool isLight() const { return m_isLight; }
    QString monoFont() const { return m_monoFont; }
    QString uiFont() const { return m_uiFont; }

    const std::array<QColor, 16>& ansiPalette() const { return m_ansiPalette; }
    QVariantList ansiPaletteVariant() const;

    void reload();
    bool loadFromColorsToml(const QString& content, bool forceLight = false);
    void applyTokyoNightDefaults();

signals:
    void themeChanged();

private:
    void setupWatcher();
    void detectFonts();
    void deriveSurfaces(const QColor& bg, const QColor& fg, bool light, const QColor& explicitMuted);

    QFileSystemWatcher m_watcher;
    QTimer m_reloadTimer;
    QString m_currentDirOverride;

    QColor m_background;
    QColor m_surface;
    QColor m_surfaceAlt;
    QColor m_surfaceHover;
    QColor m_border;
    QColor m_borderStrong;
    QColor m_foreground;
    QColor m_muted;
    QColor m_accent;
    QColor m_onAccent;
    QColor m_green;
    QColor m_yellow;
    QColor m_red;
    QColor m_blue;
    QColor m_cyan;
    QColor m_magenta;
    bool m_isLight = false;

    QString m_monoFont;
    QString m_uiFont;
    std::array<QColor, 16> m_ansiPalette;
};

} // namespace omamox
