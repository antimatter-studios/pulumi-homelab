FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends acl dbus dbus-user-session libpam-systemd python3 systemd-sysv \
 && rm -rf /var/lib/apt/lists/*
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
