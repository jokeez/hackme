#include <stdio.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include "ok_json.h"

int main(void) {
	static unsigned char raw[65536];
	size_t n = fread(raw, 1, sizeof(raw), stdin);
	if (n == 0) {
		return 0;
	}
	if (n > OKJ_MAX_JSON_LEN) {
		n = OKJ_MAX_JSON_LEN;
	}
	char *buf = (char *)malloc(n);
	if (!buf) {
		return 0;
	}
	memcpy(buf, raw, n);
	OkJsonParser parser;
	okj_init(&parser, buf, (uint16_t)n);
	(void)okj_parse(&parser);
	free(buf);
	return 0;
}
