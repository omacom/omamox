cmake_minimum_required(VERSION 3.22)
project(omamox-app VERSION 1.0.0 LANGUAGES C CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

set(CMAKE_AUTOMOC ON)
set(CMAKE_AUTORCC ON)

set(QT_NO_PRIVATE_MODULE_WARNING ON)
find_package(Qt6 REQUIRED COMPONENTS
    Core
    Gui
    GuiPrivate
    Qml
    Quick
    QuickControls2
    Network
)

find_package(ghostty-vt REQUIRED)
find_package(PkgConfig REQUIRED)
pkg_check_modules(FFMPEG REQUIRED IMPORTED_TARGET libavcodec libswscale libavutil)
pkg_check_modules(WAYLAND_CLIENT REQUIRED IMPORTED_TARGET wayland-client)

find_package(Qt6 OPTIONAL_COMPONENTS Test)

set(OMAMOX_CORE_SOURCES
    src/theme_manager.h
    src/theme_manager.cpp
    src/host_store.h
    src/host_store.cpp
    src/api_client.h
    src/api_client.cpp
    src/omamox_controller.h
    src/omamox_controller.cpp
    src/agent_chat_controller.h
    src/agent_chat_controller.cpp
    src/vt_terminal.h
    src/vt_terminal.cpp
    src/pty_process.h
    src/pty_process.cpp
    src/terminal_item.h
    src/terminal_item.cpp
    src/gliff_client.h
    src/gliff_client.cpp
    src/vnc_client.h
    src/vnc_client.cpp
    src/wayland_shortcuts_inhibit_protocol.h
    src/wayland_shortcuts_inhibit_protocol.c
    src/wayland_shortcut_inhibitor.h
    src/wayland_shortcut_inhibitor.cpp
    src/desktop_item.h
    src/desktop_item.cpp
)

add_library(omamox_core STATIC
    ${OMAMOX_CORE_SOURCES}
    qml/qml.qrc
)

target_include_directories(omamox_core PUBLIC
    ${CMAKE_CURRENT_SOURCE_DIR}/src
)

target_link_libraries(omamox_core PUBLIC
    Qt6::Core
    Qt6::Gui
    Qt6::GuiPrivate
    Qt6::Qml
    Qt6::Quick
    Qt6::QuickControls2
    Qt6::Network
    ghostty-vt::ghostty-vt
    PkgConfig::FFMPEG
    PkgConfig::WAYLAND_CLIENT
    util
)

target_compile_options(omamox_core PRIVATE
    -Wall
    -Wextra
    -Wno-unused-parameter
)

add_executable(omamox-app
    src/main.cpp
)

target_link_libraries(omamox-app PRIVATE omamox_core)

install(TARGETS omamox-app RUNTIME DESTINATION bin)

if(Qt6Test_FOUND)
    enable_testing()

    add_executable(test_vt_terminal tests/test_vt_terminal.cpp)
    target_link_libraries(test_vt_terminal PRIVATE omamox_core Qt6::Test)
    add_test(NAME vt_terminal COMMAND test_vt_terminal)
    set_tests_properties(vt_terminal PROPERTIES ENVIRONMENT "QT_QPA_PLATFORM=offscreen")

    add_executable(test_theme_host tests/test_theme_host.cpp)
    target_link_libraries(test_theme_host PRIVATE omamox_core Qt6::Test)
    add_test(NAME theme_host COMMAND test_theme_host)
    set_tests_properties(theme_host PROPERTIES ENVIRONMENT "QT_QPA_PLATFORM=offscreen")

    add_executable(test_qml_smoke tests/test_qml_smoke.cpp)
    target_link_libraries(test_qml_smoke PRIVATE omamox_core Qt6::Test)
    add_test(NAME qml_smoke COMMAND test_qml_smoke)
    set_tests_properties(qml_smoke PROPERTIES ENVIRONMENT "QT_QPA_PLATFORM=offscreen")

    add_executable(test_agent_chat tests/test_agent_chat.cpp)
    target_link_libraries(test_agent_chat PRIVATE omamox_core Qt6::Test)
    add_test(NAME agent_chat COMMAND test_agent_chat)
    set_tests_properties(agent_chat PROPERTIES ENVIRONMENT "QT_QPA_PLATFORM=offscreen")
endif()
