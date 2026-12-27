# Security model

Only give Pluto configurations and executables you trust. Anyone who can edit those files or control the executable search path can run commands with the agent account's permissions. Run with a dedicated user, a minimal environment and a private socket directory. Keep scripts and configuration outside directories writable by other users.

Child processes inherit the agent's environment. Arguments can be visible in process listings. The agent forwards stdout and stderr to logs. Protect log storage, filter sensitive output in the collector and drain the stream continuously. The control interface can start and stop any configured plugin. Treat access to the socket and its directory as administrative access.

Process groups support cleanup on a normal stop. They provide no sandbox. Use an external supervisor or container for resource limits and cleanup after a hard kill, a crash or a program leaving its process group. Never expose the local socket over an untrusted network.

## Reporting

Report potential vulnerabilities privately to the repository owner. Include the affected version, operating system and a minimal example using synthetic data. Remove credentials, production configurations and identifying logs before sharing a report.
