#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <sys/socket.h>

#define __XCHANGE_INTERNAL_API__
#include "redisx-priv.h"

/*
 * Parse-only RESP reply fuzz: feed stdin into a local socketpair and drive
 * redisxReadReplyAsync — no live Redis / Valkey server.
 */
int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) {
		return 0;
	}

	int sv[2];
	if (socketpair(AF_UNIX, SOCK_STREAM, 0, sv) != 0) {
		return 0;
	}
	(void)write(sv[1], buf, n);
	shutdown(sv[1], SHUT_WR);
	close(sv[1]);

	Redis redis;
	RedisPrivate rp;
	RedisClient clients[3];
	ClientPrivate cp;
	memset(&redis, 0, sizeof(redis));
	memset(&rp, 0, sizeof(rp));
	memset(clients, 0, sizeof(clients));
	memset(&cp, 0, sizeof(cp));

	redis.id = (char *)"fuzz";
	redis.priv = &rp;
	redis.interactive = &clients[0];
	rp.clients = clients;
	xmut_init(&rp.configLock);

	xmut_init(&cp.readLock);
	xmut_init(&cp.writeLock);
	xmut_init(&cp.pendingLock);
	cp.redis = &redis;
	cp.isEnabled = TRUE;
	cp.socket = sv[0];
	cp.timeoutMillis = 100;
	cp.idx = REDISX_INTERACTIVE_CHANNEL;
	clients[0].priv = &cp;

	int status = 0;
	RESP *resp = redisxReadReplyAsync(&clients[0], &status);
	if (resp) {
		redisxDestroyRESP(resp);
	}
	(void)redisxClearAttributesAsync(&clients[0]);

	close(sv[0]);
	xmut_destroy(&cp.readLock);
	xmut_destroy(&cp.writeLock);
	xmut_destroy(&cp.pendingLock);
	xmut_destroy(&rp.configLock);
	return 0;
}
