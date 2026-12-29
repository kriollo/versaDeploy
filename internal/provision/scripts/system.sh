# Swap and kernel settings. A server that already has swap keeps it.
swap_now="$(awk 'NR>1 {s+=$3} END {print int(s/1024)}' /proc/swaps)"
if [ "$swap_now" -gt 0 ]; then
    ok "Swap already configured (${swap_now} MB) — left as is"
elif [ "${SWAP_MB:-0}" -gt 0 ]; then
    # never more than a quarter of the free disk
    free="$(df -Pm / | awk 'NR==2 {print $4}')"
    size=$((SWAP_MB < free / 4 ? SWAP_MB : free / 4))
    [ "$size" -ge 256 ] || die "not enough free disk for swap (${free} MB free)"
    f=/swapfile
    [ ! -e "$f" ] || die "${f} exists but isn't in use: check it by hand"
    if [ "$(stat -f -c %T /)" = btrfs ]; then
        # a swap file on btrfs can't be copy-on-write
        btrfs filesystem mkswapfile --size "${size}m" "$f" >/dev/null 2>&1 || die "btrfs-progs 6.1+ is needed for a swap file on btrfs"
    else
        (umask 077; dd if=/dev/zero of="$f" bs=1M count="$size" status=none) || { rm -f "$f"; die "couldn't write ${f}"; }
        mkswap "$f" >/dev/null || { rm -f "$f"; die "mkswap failed on ${f}"; }
    fi
    selinux_label swapfile_t "$f" "$f"
    if swapon "$f"; then
        grep -q "^${f}[[:space:]]" /etc/fstab || echo "${f} none swap sw 0 0" >> /etc/fstab
        ok "Swap: ${size} MB in ${f}"
    else
        rm -f "$f"
        warn "This server doesn't allow swap (a container, or the provider disables it)"
    fi
fi

conf=/etc/sysctl.d/60-versa.conf
mkdir -p /etc/sysctl.d
{
    echo "# Generado por versaDeploy (provision.swap)"
    # swap is the safety net, not a place for live processes
    echo "vm.swappiness = 10"
    # connections waiting to be accepted; only raised (128 on older kernels)
    [ "$(cat /proc/sys/net/core/somaxconn 2>/dev/null || echo 0)" -gt 4096 ] || echo "net.core.somaxconn = 4096"
    # Redis forks to save: without it a save fails when more than half the RAM is in use
    if command -v redis-server >/dev/null 2>&1 || [ -x /usr/local/bin/dragonfly ]; then echo "vm.overcommit_memory = 1"; fi
} > "$conf"
sysctl -q -p "$conf" 2>/dev/null || warn "Some kernel settings can't be changed here (a container?)"
ok "Kernel settings: ${conf}"
