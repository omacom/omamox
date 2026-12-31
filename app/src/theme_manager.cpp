#include "theme_manager.h"

#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QFontDatabase>
#include <QHash>
#include <QRegularExpression>
#include <QStandardPaths>
#include <cmath>

namespace omamox {

namespace {

double relativeLuminance(const QColor& c) {
    auto linear = [](double v) {
        return v <= 0.04045 ? v / 12.92 : std::pow((v + 0.055) / 1.055, 2.4);
    };
    return 0.2126 * linear(c.redF()) + 0.7152 * linear(c.greenF()) + 0.0722 * linear(c.blueF());
}

QColor mixColor(const QColor& a, const QColor& b, double t) {
    auto blend = [t](int x, int y) {
        return qBound(0, static_cast<int>(std::lround(x * (1.0 - t) + y * t)), 255);
    };
    return QColor(blend(a.red(), b.red()), blend(a.green(), b.green()), blend(a.blue(), b.blue()));
}

bool isStrictHex(const QString& s) {
    static const QRegularExpression re(QStringLiteral("^#[0-9a-fA-F]{6}$"));
    return re.match(s).hasMatch();
}

QColor pickColor(const QHash<QString, QColor>& colors, const QStringList& keys, const QColor& fallback) {
    for (const QString& k : keys) {
        auto it = colors.constFind(k);
        if (it != colors.constEnd() && it->isValid()) {
            return *it;
        }
    }
    return fallback;
}

bool isDistinctGreen(const QColor& c, const QColor& accent) {
    if (c == accent) {
        return false;
    }
    int h = c.hslHue();
    double s = c.hslSaturationF();
    return s >= 0.15 && h >= 80 && h <= 170;
}

QColor pickGreenColor(const QHash<QString, QColor>& colors, const QColor& accent) {
    for (const QString& k : {QStringLiteral("green"), QStringLiteral("color2"),
                             QStringLiteral("bright_green"), QStringLiteral("color10")}) {
        auto it = colors.constFind(k);
        if (it != colors.constEnd() && isDistinctGreen(*it, accent)) {
            return *it;
        }
    }
    const QColor crisp(QStringLiteral("#34c759"));
    return (accent != crisp) ? crisp : QColor(QStringLiteral("#9ece6a"));
}

QStringList omarchyCurrentDirs(const QString& overrideDir) {
    if (!overrideDir.trimmed().isEmpty()) {
        return {QDir::cleanPath(overrideDir.trimmed())};
    }
    QStringList dirs;
    const QString home = QDir::homePath();
    const QString xdgState = qEnvironmentVariable("XDG_STATE_HOME").trimmed();
    if (!xdgState.isEmpty()) {
        dirs << QDir(xdgState).filePath(QStringLiteral("omarchy/current"));
    } else if (!home.isEmpty()) {
        dirs << QDir(home).filePath(QStringLiteral(".local/state/omarchy/current"));
    }
    const QString xdgConfig = qEnvironmentVariable("XDG_CONFIG_HOME").trimmed();
    if (!xdgConfig.isEmpty()) {
        dirs << QDir(xdgConfig).filePath(QStringLiteral("omarchy/current"));
    } else if (!home.isEmpty()) {
        dirs << QDir(home).filePath(QStringLiteral(".config/omarchy/current"));
    }
    dirs.removeDuplicates();
    return dirs;
}

} // namespace

ThemeManager::ThemeManager(QObject* parent, const QString& currentDirOverride)
    : QObject(parent)
    , m_currentDirOverride(currentDirOverride) {
    detectFonts();
    applyTokyoNightDefaults();

    m_reloadTimer.setSingleShot(true);
    m_reloadTimer.setInterval(80);
    connect(&m_reloadTimer, &QTimer::timeout, this, [this]() {
        reload();
        setupWatcher();
    });

    connect(&m_watcher, &QFileSystemWatcher::fileChanged, this, [this]() {
        m_reloadTimer.start();
    });
    connect(&m_watcher, &QFileSystemWatcher::directoryChanged, this, [this]() {
        m_reloadTimer.start();
    });

    reload();
    setupWatcher();
}

void ThemeManager::detectFonts() {
    const QStringList families = QFontDatabase::families();

    auto pickFont = [&families](const QStringList& preferred, const QString& fallback) {
        for (const QString& name : preferred) {
            if (families.contains(name, Qt::CaseInsensitive)) {
                return name;
            }
        }
        return fallback;
    };

    m_monoFont = pickFont({
        QStringLiteral("JetBrainsMono Nerd Font Mono"),
        QStringLiteral("JetBrainsMono Nerd Font"),
        QStringLiteral("JetBrains Mono"),
        QStringLiteral("CaskaydiaMono Nerd Font"),
        QStringLiteral("FiraCode Nerd Font"),
        QStringLiteral("DejaVu Sans Mono"),
        QStringLiteral("Liberation Mono"),
    }, QStringLiteral("monospace"));

    m_uiFont = pickFont({
        QStringLiteral("Inter"),
        QStringLiteral("Adwaita Sans"),
        QStringLiteral("Cantarell"),
        QStringLiteral("Noto Sans"),
        QStringLiteral("DejaVu Sans"),
    }, QStringLiteral("sans-serif"));
}

void ThemeManager::applyTokyoNightDefaults() {
    m_isLight = false;
    m_background = QColor(QStringLiteral("#1a1b26"));
    m_foreground = QColor(QStringLiteral("#c0caf5"));
    m_accent = QColor(QStringLiteral("#7aa2f7"));
    m_blue = QColor(QStringLiteral("#7aa2f7"));
    m_green = QColor(QStringLiteral("#9ece6a"));
    m_yellow = QColor(QStringLiteral("#e0af68"));
    m_red = QColor(QStringLiteral("#f7768e"));
    m_cyan = QColor(QStringLiteral("#7dcfff"));
    m_magenta = QColor(QStringLiteral("#bb9af7"));
    deriveSurfaces(m_background, m_foreground, false, QColor(QStringLiteral("#565f89")));

    m_ansiPalette = {
        QColor(QStringLiteral("#15161e")),
        QColor(QStringLiteral("#f7768e")),
        QColor(QStringLiteral("#9ece6a")),
        QColor(QStringLiteral("#e0af68")),
        QColor(QStringLiteral("#7aa2f7")),
        QColor(QStringLiteral("#bb9af7")),
        QColor(QStringLiteral("#7dcfff")),
        QColor(QStringLiteral("#a9b1d6")),
        QColor(QStringLiteral("#414868")),
        QColor(QStringLiteral("#f7768e")),
        QColor(QStringLiteral("#9ece6a")),
        QColor(QStringLiteral("#e0af68")),
        QColor(QStringLiteral("#7aa2f7")),
        QColor(QStringLiteral("#bb9af7")),
        QColor(QStringLiteral("#7dcfff")),
        QColor(QStringLiteral("#c0caf5")),
    };
}

void ThemeManager::deriveSurfaces(const QColor& bg, const QColor& fg, bool light, const QColor& explicitMuted) {
    m_isLight = light;
    m_background = bg;
    m_foreground = fg;
    if (light) {
        m_surface = mixColor(bg, Qt::black, 0.035);
        m_surfaceAlt = mixColor(bg, Qt::black, 0.07);
        m_surfaceHover = mixColor(bg, Qt::black, 0.11);
    } else {
        m_surface = mixColor(bg, fg, 0.045);
        m_surfaceAlt = mixColor(bg, fg, 0.085);
        m_surfaceHover = mixColor(bg, fg, 0.13);
    }

    // Hairlines are translucent so they read the same on every surface.
    m_border = light ? QColor(Qt::black) : fg;
    m_border.setAlphaF(0.10f);
    m_borderStrong = m_border;
    m_borderStrong.setAlphaF(0.18f);

    // Text on accent fills: whichever of background/foreground contrasts more with the accent.
    const double accentLum = relativeLuminance(m_accent);
    m_onAccent = std::abs(relativeLuminance(bg) - accentLum) >= std::abs(relativeLuminance(fg) - accentLum) ? bg : fg;

    m_muted = mixColor(fg, bg, 0.45);
    if (explicitMuted.isValid() &&
        std::abs(relativeLuminance(explicitMuted) - relativeLuminance(bg)) > 0.04) {
        m_muted = explicitMuted;
    }
}

void ThemeManager::setupWatcher() {
    const QStringList existing = m_watcher.files() + m_watcher.directories();
    if (!existing.isEmpty()) {
        m_watcher.removePaths(existing);
    }

    QStringList watchPaths;
    for (const QString& currentDir : omarchyCurrentDirs(m_currentDirOverride)) {
        // Watch nearest existing ancestor so creating omarchy/current later still fires without restart.
        QString ancestor = currentDir;
        while (!QFileInfo::exists(ancestor) && ancestor != QLatin1String("/") && !ancestor.isEmpty()) {
            const QString parent = QFileInfo(ancestor).absolutePath();
            if (parent == ancestor) break;
            ancestor = parent;
        }
        if (QFileInfo::exists(ancestor)) {
            watchPaths << ancestor;
            const QString ancestorParent = QFileInfo(ancestor).absolutePath();
            if (QFileInfo::exists(ancestorParent)) {
                watchPaths << ancestorParent;
            }
        }

        const QString themeDir = QDir(currentDir).filePath(QStringLiteral("theme"));
        const QString colorsFile = QDir(themeDir).filePath(QStringLiteral("colors.toml"));
        const QString genFile = QDir(currentDir).filePath(QStringLiteral("theme.generation"));

        for (const QString& candidate : {currentDir, themeDir, colorsFile, genFile}) {
            if (QFileInfo::exists(candidate)) {
                watchPaths << candidate;
                const QString canonical = QFileInfo(candidate).canonicalFilePath();
                if (!canonical.isEmpty() && canonical != candidate && QFileInfo::exists(canonical)) {
                    watchPaths << canonical;
                }
            }
        }
    }

    watchPaths.removeDuplicates();
    for (const QString& p : watchPaths) {
        m_watcher.addPath(p);
    }
}

void ThemeManager::reload() {
    bool loaded = false;
    for (const QString& currentDir : omarchyCurrentDirs(m_currentDirOverride)) {
        const QString themeDir = QDir(currentDir).filePath(QStringLiteral("theme"));
        const QString tomlPath = QDir(themeDir).filePath(QStringLiteral("colors.toml"));
        QFile tomlFile(tomlPath);
        if (tomlFile.open(QIODevice::ReadOnly | QIODevice::Text)) {
            const bool lightMarker = QFileInfo::exists(QDir(themeDir).filePath(QStringLiteral("light.mode")));
            if (loadFromColorsToml(QString::fromUtf8(tomlFile.readAll()), lightMarker)) {
                loaded = true;
                break;
            }
        }
    }

    if (!loaded) {
        applyTokyoNightDefaults();
    }
    emit themeChanged();
}

bool ThemeManager::loadFromColorsToml(const QString& content, bool forceLight) {
    QHash<QString, QColor> colors;
    QString mode;

    const QStringList lines = content.split(QLatin1Char('\n'));
    for (QString line : lines) {
        line = line.trimmed();
        if (line.isEmpty() || line.startsWith(QLatin1Char('#')) || line.startsWith(QLatin1Char('['))) {
            continue;
        }
        const int eq = line.indexOf(QLatin1Char('='));
        if (eq <= 0) {
            continue;
        }
        const QString key = line.left(eq).trimmed().toLower();
        QString val = line.mid(eq + 1).trimmed();

        if (val.size() >= 2 && (val.startsWith(QLatin1Char('"')) || val.startsWith(QLatin1Char('\'')))) {
            const QChar quote = val.at(0);
            const int end = val.indexOf(quote, 1);
            if (end < 0) {
                continue;
            }
            val = val.mid(1, end - 1).trimmed();
        } else {
            const int commentIdx = val.indexOf(QLatin1Char('#'), 1);
            if (commentIdx > 0) {
                val = val.left(commentIdx).trimmed();
            }
        }

        if (key == QLatin1String("mode") || key == QLatin1String("theme_type")) {
            const QString lower = val.toLower();
            if (lower == QLatin1String("light") || lower == QLatin1String("dark")) {
                if (key == QLatin1String("mode") || mode.isEmpty()) {
                    mode = lower;
                }
            }
            continue;
        }

        if (isStrictHex(val)) {
            colors.insert(key, QColor(val.toLower()));
        }
    }

    if (!colors.contains(QStringLiteral("background")) || !colors.contains(QStringLiteral("foreground"))) {
        return false;
    }

    const QColor bg = colors.value(QStringLiteral("background"));
    const QColor fg = colors.value(QStringLiteral("foreground"));
    const bool light = forceLight || mode == QLatin1String("light") || relativeLuminance(bg) > 0.5;

    m_accent = pickColor(colors, {QStringLiteral("accent"), QStringLiteral("blue"), QStringLiteral("color4"), QStringLiteral("color12")}, QColor(QStringLiteral("#7aa2f7")));
    m_blue = pickColor(colors, {QStringLiteral("blue"), QStringLiteral("color4"), QStringLiteral("color12"), QStringLiteral("accent")}, QColor(QStringLiteral("#7aa2f7")));
    m_green = pickGreenColor(colors, m_accent);
    m_yellow = pickColor(colors, {QStringLiteral("yellow"), QStringLiteral("orange"), QStringLiteral("color3"), QStringLiteral("color11")}, QColor(QStringLiteral("#e0af68")));
    m_red = pickColor(colors, {QStringLiteral("red"), QStringLiteral("color1"), QStringLiteral("color9")}, QColor(QStringLiteral("#f7768e")));
    m_cyan = pickColor(colors, {QStringLiteral("cyan"), QStringLiteral("color6"), QStringLiteral("color14")}, QColor(QStringLiteral("#7dcfff")));
    m_magenta = pickColor(colors, {QStringLiteral("magenta"), QStringLiteral("color5"), QStringLiteral("color13")}, QColor(QStringLiteral("#bb9af7")));

    QColor explicitMuted;
    for (const QString& k : {QStringLiteral("muted"), QStringLiteral("dark_foreground"), QStringLiteral("color8")}) {
        if (colors.contains(k)) {
            explicitMuted = colors.value(k);
            break;
        }
    }
    deriveSurfaces(bg, fg, light, explicitMuted);

    const std::array<QColor, 16> fallbackAnsi = {
        pickColor(colors, {QStringLiteral("dark_background")}, light ? mixColor(fg, bg, 0.2) : mixColor(bg, Qt::black, 0.2)),
        m_red, m_green, m_yellow, m_blue, m_magenta, m_cyan,
        mixColor(fg, bg, 0.15),
        m_muted,
        pickColor(colors, {QStringLiteral("bright_red")}, m_red.lighter(110)),
        pickColor(colors, {QStringLiteral("bright_green")}, m_green.lighter(110)),
        pickColor(colors, {QStringLiteral("bright_yellow")}, m_yellow.lighter(110)),
        pickColor(colors, {QStringLiteral("bright_blue")}, m_blue.lighter(110)),
        pickColor(colors, {QStringLiteral("bright_magenta")}, m_magenta.lighter(110)),
        pickColor(colors, {QStringLiteral("bright_cyan")}, m_cyan.lighter(110)),
        pickColor(colors, {QStringLiteral("bright_foreground")}, fg),
    };

    for (int i = 0; i < 16; ++i) {
        const QString key = QStringLiteral("color%1").arg(i);
        m_ansiPalette[static_cast<size_t>(i)] = colors.contains(key) ? colors.value(key) : fallbackAnsi[static_cast<size_t>(i)];
    }

    return true;
}

QVariantList ThemeManager::ansiPaletteVariant() const {
    QVariantList list;
    list.reserve(16);
    for (const QColor& c : m_ansiPalette) {
        list.append(c);
    }
    return list;
}

} // namespace omamox
