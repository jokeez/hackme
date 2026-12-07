#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "hiredis.h"

int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) {
		return 0;
	}
	redisReader *reader = redisReaderCreate();
	if (!reader) {
		return 0;
	}
	if (redisReaderFeed(reader, buf, n) == REDIS_OK) {
		void *reply = NULL;
		while (redisReaderGetReply(reader, &reply) == REDIS_OK && reply != NULL) {
			freeReplyObject(reply);
			reply = NULL;
		}
	}
	redisReaderFree(reader);
	return 0;
}
