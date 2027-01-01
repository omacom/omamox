#pragma once

#include <QMetaObject>
#include <QObject>
#include <QPointer>

class QEvent;
class QWindow;

struct wl_display;
struct wl_seat;
struct wl_surface;
struct zwp_keyboard_shortcuts_inhibit_manager_v1;
struct zwp_keyboard_shortcuts_inhibitor_v1;

namespace omamox {

// Inhibits Wayland compositor keyboard shortcuts (e.g. Super, Alt+Tab) for a QWindow
// using zwp_keyboard_shortcuts_inhibit_manager_v1 so they reach the focused VM screen.
// Safe no-op on non-Wayland platforms (offscreen tests, X11, etc.).
class WaylandShortcutInhibitor : public QObject {
public:
    explicit WaylandShortcutInhibitor(QObject* parent = nullptr) : QObject(parent) {}
    ~WaylandShortcutInhibitor() override;

    WaylandShortcutInhibitor(const WaylandShortcutInhibitor&) = delete;
    WaylandShortcutInhibitor& operator=(const WaylandShortcutInhibitor&) = delete;

    // Enables or disables shortcut inhibition on `window`. Returns true iff currently inhibited.
    bool setInhibited(QWindow* window, bool inhibit);
    void release();
    bool isInhibited() const { return m_inhibitor != nullptr; }

protected:
    bool eventFilter(QObject* watched, QEvent* event) override;

private:
    bool ensureManager(wl_display* display);

    wl_display* m_display = nullptr;
    zwp_keyboard_shortcuts_inhibit_manager_v1* m_manager = nullptr;
    zwp_keyboard_shortcuts_inhibitor_v1* m_inhibitor = nullptr;
    wl_surface* m_surface = nullptr;
    wl_seat* m_seat = nullptr;
    bool m_probed = false;

    QPointer<QWindow> m_window;
    QMetaObject::Connection m_windowDestroyedConn;
};

} // namespace omamox
