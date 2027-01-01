#include "wayland_shortcut_inhibitor.h"
#include "wayland_shortcuts_inhibit_protocol.h"

#include <QByteArray>
#include <QEvent>
#include <QGuiApplication>
#include <QPlatformSurfaceEvent>
#include <QWindow>
#include <qpa/qplatformnativeinterface.h>

#include <wayland-client.h>

#include <cstring>

namespace omamox {

namespace {

struct RegistryProbe {
    zwp_keyboard_shortcuts_inhibit_manager_v1* manager = nullptr;
};

void onRegistryGlobal(void* data, wl_registry* registry, uint32_t name,
                      const char* interface, uint32_t version) {
    auto* probe = static_cast<RegistryProbe*>(data);
    if (!probe->manager &&
        std::strcmp(interface, zwp_keyboard_shortcuts_inhibit_manager_v1_interface.name) == 0) {
        const uint32_t bindVersion = version < 1 ? version : 1;
        probe->manager = static_cast<zwp_keyboard_shortcuts_inhibit_manager_v1*>(
            wl_registry_bind(registry, name, &zwp_keyboard_shortcuts_inhibit_manager_v1_interface, bindVersion));
    }
}

void onRegistryGlobalRemove(void*, wl_registry*, uint32_t) {}

const wl_registry_listener kRegistryListener = {
    onRegistryGlobal,
    onRegistryGlobalRemove,
};

void onInhibitorActive(void*, zwp_keyboard_shortcuts_inhibitor_v1*) {}
void onInhibitorInactive(void*, zwp_keyboard_shortcuts_inhibitor_v1*) {}

const zwp_keyboard_shortcuts_inhibitor_v1_listener kInhibitorListener = {
    onInhibitorActive,
    onInhibitorInactive,
};

} // namespace

WaylandShortcutInhibitor::~WaylandShortcutInhibitor() {
    release();
    if (m_manager) {
        zwp_keyboard_shortcuts_inhibit_manager_v1_destroy(m_manager);
        m_manager = nullptr;
        if (m_display) {
            wl_display_flush(m_display);
        }
    }
}

bool WaylandShortcutInhibitor::eventFilter(QObject* watched, QEvent* event) {
    if (watched == m_window && event->type() == QEvent::PlatformSurface) {
        auto* surfaceEv = static_cast<QPlatformSurfaceEvent*>(event);
        if (surfaceEv->surfaceEventType() == QPlatformSurfaceEvent::SurfaceAboutToBeDestroyed) {
            release();
        }
    }
    return QObject::eventFilter(watched, event);
}

bool WaylandShortcutInhibitor::ensureManager(wl_display* display) {
    if (!display) return false;
    if (m_manager && m_display == display) return true;
    if (m_probed && m_display == display) return false;

    m_display = display;
    m_probed = true;

    wl_event_queue* queue = wl_display_create_queue(display);
    if (!queue) return false;

    auto* wrapped = static_cast<wl_display*>(wl_proxy_create_wrapper(display));
    if (!wrapped) {
        wl_event_queue_destroy(queue);
        return false;
    }
    wl_proxy_set_queue(reinterpret_cast<wl_proxy*>(wrapped), queue);

    RegistryProbe probe;
    wl_registry* registry = wl_display_get_registry(wrapped);
    if (registry) {
        wl_registry_add_listener(registry, &kRegistryListener, &probe);
        wl_display_roundtrip_queue(display, queue);
        wl_registry_destroy(registry);
    }

    if (probe.manager) {
        // Attach the bound manager back to the default queue before destroying our temporary queue.
        wl_proxy_set_queue(reinterpret_cast<wl_proxy*>(probe.manager), nullptr);
        m_manager = probe.manager;
    }

    wl_proxy_wrapper_destroy(wrapped);
    wl_event_queue_destroy(queue);
    return m_manager != nullptr;
}

bool WaylandShortcutInhibitor::setInhibited(QWindow* window, bool inhibit) {
    if (!inhibit || !window) {
        release();
        return false;
    }

#if QT_CONFIG(wayland)
    auto* wlApp = qApp ? qApp->nativeInterface<QNativeInterface::QWaylandApplication>() : nullptr;
    auto* pni = QGuiApplication::platformNativeInterface();
    if (!wlApp || !pni) {
        release();
        return false;
    }

    wl_display* display = wlApp->display();
    wl_seat* seat = wlApp->lastInputSeat();
    if (!seat) seat = wlApp->seat();
    auto* surface = static_cast<wl_surface*>(
        pni->nativeResourceForWindow(QByteArrayLiteral("surface"), window));

    if (!display || !seat || !surface || !ensureManager(display)) {
        release();
        return false;
    }

    if (m_inhibitor && m_surface == surface && m_seat == seat && m_window == window) {
        return true;
    }

    release();

    m_inhibitor = zwp_keyboard_shortcuts_inhibit_manager_v1_inhibit_shortcuts(m_manager, surface, seat);
    if (!m_inhibitor) {
        return false;
    }
    zwp_keyboard_shortcuts_inhibitor_v1_add_listener(m_inhibitor, &kInhibitorListener, nullptr);
    wl_display_flush(display);

    m_surface = surface;
    m_seat = seat;
    m_window = window;
    window->installEventFilter(this);
    m_windowDestroyedConn = QObject::connect(window, &QObject::destroyed,
                                             [this]() { release(); });
    return true;
#else
    Q_UNUSED(window);
    release();
    return false;
#endif
}

void WaylandShortcutInhibitor::release() {
    if (m_window) {
        m_window->removeEventFilter(this);
    }
    QObject::disconnect(m_windowDestroyedConn);
    m_window.clear();
    m_surface = nullptr;
    m_seat = nullptr;

    if (m_inhibitor) {
        zwp_keyboard_shortcuts_inhibitor_v1_destroy(m_inhibitor);
        m_inhibitor = nullptr;
        if (m_display) {
            wl_display_flush(m_display);
        }
    }
}

} // namespace omamox
