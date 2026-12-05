# Plex entrypoint

This static Go binary is PID 1 for Plex Media Server. It forwards signals, reaps zombie processes, and updates `Preferences.xml` at startup.

## Lineage

The configuration behavior and environment variable interface come from earlier Plex container entrypoints:

1. [plexinc/pms-docker](https://github.com/plexinc/pms-docker) introduced the official Plex Docker `Preferences.xml` and claim-token setup scripts.
2. `onedr0p/containers` adapted those scripts into a rootless, S6-free Bash entrypoint for Kubernetes homelabs.
3. [home-operations/containers](https://github.com/home-operations/containers/blob/main/apps/plex/entrypoint.sh) continued `onedr0p/containers` with `PLEX_CLAIM_TOKEN`, `PLEX_ADVERTISE_URL`, `PLEX_NO_AUTH_NETWORKS`, `PLEX_PREFERENCE_*`, and `PLEX_PURGE_CODECS`.
