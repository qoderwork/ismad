#!/bin/sh
# RPM %post for ismad.
#
# This package ships the binary only. The service unit, config, runtime dirs
# and /etc/ismad/installed.json are all owned by `ismad install` — see the
# nfpms comment in .goreleaser.yaml for why.
#
# So %post does exactly one thing: reload systemd, because a unit written by a
# previous `ismad install` points at /usr/local/bin/ismad and would otherwise
# keep running the replaced inode until the next manual daemon-reload.
#
# Deliberately NOT done here:
#   - create the service user        (ismad install does it, -u/--create-user)
#   - render or overwrite the unit   (would silently drop watchdog/user settings)
#   - write /etc/ismad/ismad.yaml    (would clobber the operator's config)
#   - install /etc/sudoers.d/ismad   (generated for review, installed by hand)
#   - enable/start the service       (may not be installed yet on a fresh host)
set -e

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload || true
fi

# Tell the operator the next step, but do not fail the transaction over it.
if [ ! -f /etc/ismad/installed.json ]; then
    cat <<'EOF'
ismad: package installed but not yet configured.
       Run: ismad install --user ismad --create-user
       This creates the unit, config, runtime dirs and state file.
EOF
fi

exit 0
