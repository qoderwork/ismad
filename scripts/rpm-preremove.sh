#!/bin/sh
# RPM %preun for ismad.
#
# $1 == 0 -> full removal;  $1 == 1 -> upgrade (rpm -U).
#
# On upgrade, leave everything alone: the incoming package replaces the same
# binary path and `ismad install` (if re-run) reconciles the rest.
#
# On removal, stop and disable the service if `ismad install` had enabled it.
# The unit file, config and data are intentionally NOT deleted here — rpm only
# owns the binary. Removing them would make `rpm -e` silently destroy the
# operator's config, and would leave /etc/ismad/installed.json pointing at
# files that no longer exist. Use `ismad uninstall [--purge]` for that.
set -e

if [ "$1" = "0" ] && command -v systemctl >/dev/null 2>&1; then
    systemctl stop ismad.service 2>/dev/null || true
    systemctl disable ismad.service 2>/dev/null || true
    systemctl daemon-reload || true
    if [ -f /etc/ismad/installed.json ]; then
        cat <<'EOF'
ismad: service stopped and disabled.
       Config, logs, spool and the state file were kept.
       To remove them too: ismad uninstall --purge
EOF
    fi
fi

exit 0
