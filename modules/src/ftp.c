/*
 * ftp.c — native Armada module: install an FTP server and keep it running.
 *
 * An Armada module is a DAEMON. The agent starts it and supervises it: if it
 * exits, the agent restarts it with backoff, and it only stops when the operator
 * removes its deployment. So this module does not install-and-exit — it installs
 * once, then supervises vsftpd for as long as it is deployed.
 *
 * It runs as a normal native binary with full access, using the device shell
 * directly via system(). Its output is captured (the agent keeps a bounded tail)
 * and reported with its status.
 *
 *   cd modules && ./build-native.sh ftp src/ftp.c
 *   curl -X POST $SERVER/api/v1/deployments -d '{"module":"ftp"}'
 */
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

/* how often to re-check that the service is still up */
#define CHECK_INTERVAL_SECONDS 30

/* returns 1 if cmd exists on the device, else 0 */
static int have(const char *cmd) {
	char buf[256];
	snprintf(buf, sizeof buf, "command -v %s >/dev/null 2>&1", cmd);
	return system(buf) == 0;
}

/* run a shell command, return 0 on success else 1 */
static int run(const char *cmd) {
	return system(cmd) == 0 ? 0 : 1;
}

/* install vsftpd with whatever package manager the device has */
static int install(void) {
	if (have("apt-get"))
		return run("apt-get update && apt-get install -y vsftpd");
	if (have("apk"))
		return run("apk add vsftpd");
	if (have("dnf"))
		return run("dnf install -y vsftpd");
	if (have("pacman"))
		return run("pacman -S --noconfirm vsftpd");
	return 1;
}

/* returns 1 if vsftpd is currently running */
static int running(void) {
	return system("pgrep -x vsftpd >/dev/null 2>&1") == 0;
}

/* start vsftpd under whatever init system is present */
static int start(void) {
	if (have("systemctl"))
		return run("systemctl start vsftpd");
	if (have("rc-service"))
		return run("rc-service vsftpd start");
	return run("vsftpd &");
}

int main(void) {
	printf("armada: ensuring FTP server (vsftpd) is installed\n");
	fflush(stdout);

	if (install() != 0) {
		printf("armada: no supported package manager found\n");
		return 1; /* the agent will report crashed and retry with backoff */
	}

	/* Supervise for as long as we are deployed. Exiting here would be read as a
	 * crash, so the loop is the module's steady state, not a busy-wait. */
	printf("armada: supervising vsftpd (checking every %ds)\n", CHECK_INTERVAL_SECONDS);
	fflush(stdout);

	for (;;) {
		if (!running()) {
			printf("armada: vsftpd is down; starting it\n");
			fflush(stdout);
			if (start() != 0) {
				printf("armada: failed to start vsftpd\n");
				fflush(stdout);
			}
		}
		sleep(CHECK_INTERVAL_SECONDS);
	}
	/* not reached: the agent stops us with SIGTERM when the deployment is removed */
}
