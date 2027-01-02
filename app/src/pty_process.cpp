#include "pty_process.h"

#include <QCoreApplication>
#include <QTimer>
#include <QVector>
#include <cerrno>
#include <csignal>
#include <cstdlib>
#include <cstring>
#include <fcntl.h>
#include <pty.h>
#include <sys/ioctl.h>
#include <sys/wait.h>
#include <unistd.h>

extern char** environ;

namespace omamox {

namespace {

void reapChildAsync(pid_t pid, bool escalateToKill, int retries = 5) {
    if (pid <= 0) return;
    int status = 0;
    if (::waitpid(pid, &status, WNOHANG) != 0) {
        return;
    }
    if (escalateToKill) {
        ::kill(-pid, SIGKILL);
        if (::waitpid(pid, &status, WNOHANG) != 0) {
            return;
        }
    }
    if (retries > 0 && QCoreApplication::instance()) {
        QTimer::singleShot(50, [pid, retries]() {
            reapChildAsync(pid, false, retries - 1);
        });
    }
}

} // namespace

PtyProcess::PtyProcess(QObject* parent)
    : QObject(parent) {}

PtyProcess::~PtyProcess() {
    cleanupProcess();
}

bool PtyProcess::start(const QString& program, const QStringList& args, uint16_t cols, uint16_t rows) {
    cleanupProcess();

    struct winsize ws{};
    ws.ws_col = cols > 0 ? cols : 80;
    ws.ws_row = rows > 0 ? rows : 24;

    int masterFd = -1;
    int slaveFd = -1;
    if (::openpty(&masterFd, &slaveFd, nullptr, nullptr, &ws) != 0) {
        return false;
    }

    ::fcntl(masterFd, F_SETFD, FD_CLOEXEC);
    ::fcntl(slaveFd, F_SETFD, FD_CLOEXEC);

    // Prepare argv and envp before fork() so child stays strictly async-signal-safe
    QVector<QByteArray> storage;
    storage.reserve(args.size() + 1);
    storage.append(program.toLocal8Bit());
    for (const QString& a : args) {
        storage.append(a.toLocal8Bit());
    }
    QVector<char*> argv;
    argv.reserve(storage.size() + 1);
    for (QByteArray& s : storage) {
        argv.append(s.data());
    }
    argv.append(nullptr);

    QVector<QByteArray> envStorage;
    bool hasLang = false;
    if (::environ) {
        for (char** e = ::environ; *e != nullptr; ++e) {
            const QByteArray entry(*e);
            if (entry.startsWith("TERM=") || entry.startsWith("COLORTERM=") || entry.startsWith("OMAMOX_NO_BOOT_ANIM=")) {
                continue;
            }
            if (entry.startsWith("LANG=")) {
                hasLang = true;
            }
            envStorage.append(entry);
        }
    }
    envStorage.append(QByteArrayLiteral("TERM=xterm-256color"));
    envStorage.append(QByteArrayLiteral("COLORTERM=truecolor"));
    envStorage.append(QByteArrayLiteral("OMAMOX_NO_BOOT_ANIM=1"));
    if (!hasLang) {
        envStorage.append(QByteArrayLiteral("LANG=C.UTF-8"));
    }
    QVector<char*> envp;
    envp.reserve(envStorage.size() + 1);
    for (QByteArray& s : envStorage) {
        envp.append(s.data());
    }
    envp.append(nullptr);

    const pid_t pid = ::fork();
    if (pid < 0) {
        ::close(masterFd);
        ::close(slaveFd);
        return false;
    }

    if (pid == 0) {
        // Child process: strictly async-signal-safe calls only
        ::close(masterFd);
        ::setsid();
        ::ioctl(slaveFd, TIOCSCTTY, 0);
        ::dup2(slaveFd, STDIN_FILENO);
        ::dup2(slaveFd, STDOUT_FILENO);
        ::dup2(slaveFd, STDERR_FILENO);
        if (slaveFd > STDERR_FILENO) {
            ::close(slaveFd);
        }

        ::signal(SIGPIPE, SIG_DFL);
        ::signal(SIGINT, SIG_DFL);
        ::signal(SIGQUIT, SIG_DFL);
        ::signal(SIGTERM, SIG_DFL);
        ::signal(SIGHUP, SIG_DFL);

        ::execvpe(argv[0], argv.data(), envp.data());
        ::_exit(127);
    }

    // Parent process
    ::close(slaveFd);
    const int flags = ::fcntl(masterFd, F_GETFL, 0);
    if (flags >= 0) {
        ::fcntl(masterFd, F_SETFL, flags | O_NONBLOCK);
    }

    m_masterFd = masterFd;
    m_childPid = pid;
    m_notifier = new QSocketNotifier(m_masterFd, QSocketNotifier::Read, this);
    connect(m_notifier, &QSocketNotifier::activated, this, &PtyProcess::onMasterReadable);
    m_writeNotifier = new QSocketNotifier(m_masterFd, QSocketNotifier::Write, this);
    m_writeNotifier->setEnabled(false);
    connect(m_writeNotifier, &QSocketNotifier::activated, this, &PtyProcess::onMasterWritable);
    return true;
}

void PtyProcess::stop() {
    cleanupProcess();
}

void PtyProcess::write(const QByteArray& data) {
    if (m_masterFd < 0 || data.isEmpty()) return;
    m_pending.append(data);
    onMasterWritable();
}

void PtyProcess::onMasterWritable() {
    if (m_masterFd < 0 || m_pending.isEmpty()) {
        if (m_writeNotifier) m_writeNotifier->setEnabled(false);
        return;
    }
    qsizetype offset = 0;
    const qsizetype total = m_pending.size();
    while (offset < total) {
        const ssize_t n = ::write(
            m_masterFd,
            m_pending.constData() + offset,
            static_cast<size_t>(total - offset));
        if (n > 0) {
            offset += static_cast<qsizetype>(n);
        } else if (n < 0 && errno == EINTR) {
            continue;
        } else if (n < 0 && (errno == EAGAIN || errno == EWOULDBLOCK)) {
            break;
        } else {
            m_pending.clear();
            if (m_writeNotifier) m_writeNotifier->setEnabled(false);
            return;
        }
    }
    if (offset >= total) {
        m_pending.clear();
        if (m_writeNotifier) m_writeNotifier->setEnabled(false);
    } else {
        if (offset > 0) {
            m_pending.remove(0, offset);
        }
        if (m_writeNotifier) m_writeNotifier->setEnabled(true);
    }
}

void PtyProcess::resize(uint16_t cols, uint16_t rows) {
    if (m_masterFd < 0) return;
    struct winsize ws{};
    ws.ws_col = cols > 0 ? cols : 80;
    ws.ws_row = rows > 0 ? rows : 24;
    ::ioctl(m_masterFd, TIOCSWINSZ, &ws);
}

void PtyProcess::onMasterReadable() {
    if (m_masterFd < 0) return;

    QByteArray chunk;
    char buf[16384];
    bool eof = false;

    for (;;) {
        const ssize_t n = ::read(m_masterFd, buf, sizeof(buf));
        if (n > 0) {
            chunk.append(buf, static_cast<qsizetype>(n));
            if (chunk.size() >= 65536) {
                break;
            }
        } else if (n == 0) {
            eof = true;
            break;
        } else {
            if (errno == EAGAIN || errno == EWOULDBLOCK) {
                break;
            }
            if (errno == EINTR) {
                continue;
            }
            eof = true;
            break;
        }
    }

    if (!chunk.isEmpty()) {
        emit dataReceived(chunk);
    }

    if (eof) {
        int code = 0;
        if (m_childPid > 0) {
            int status = 0;
            const pid_t w = ::waitpid(m_childPid, &status, WNOHANG);
            if (w == m_childPid) {
                if (WIFEXITED(status)) {
                    code = WEXITSTATUS(status);
                } else if (WIFSIGNALED(status)) {
                    code = 128 + WTERMSIG(status);
                }
                m_childPid = -1;
            } else if (w < 0) {
                m_childPid = -1;
            }
        }
        cleanupProcess();
        emit exited(code);
    }
}

void PtyProcess::cleanupProcess() {
    m_pending.clear();
    if (m_notifier) {
        m_notifier->setEnabled(false);
        m_notifier->deleteLater();
        m_notifier = nullptr;
    }
    if (m_writeNotifier) {
        m_writeNotifier->setEnabled(false);
        m_writeNotifier->deleteLater();
        m_writeNotifier = nullptr;
    }
    if (m_masterFd >= 0) {
        ::close(m_masterFd);
        m_masterFd = -1;
    }
    if (m_childPid > 0) {
        const pid_t pid = m_childPid;
        m_childPid = -1;
        ::kill(-pid, SIGHUP);
        int status = 0;
        if (::waitpid(pid, &status, WNOHANG) == 0 && QCoreApplication::instance()) {
            QTimer::singleShot(100, [pid]() {
                reapChildAsync(pid, true);
            });
        }
    }
}

} // namespace omamox
