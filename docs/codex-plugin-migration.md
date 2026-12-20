# Codex plugin migration

The Codex marketplace now installs hooks and the Herdarchy skill from separate plugin paths. An existing Git marketplace picks up the hooks path automatically the next time Codex starts and refreshes it. Install the new `herdarchy-skill` plugin once, then trust the Herdarchy hooks once after the update. Running sessions may need `/hooks` and a re-trust in that session, or a restart.
