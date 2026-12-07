#include <stdio.h>
#include <stdint.h>
#include "ujson.h"

static void on_message(st_ujson_parser *p) {
	(void)p;
}

int main(void) {
	static unsigned char buf[65536];
	size_t n = fread(buf, 1, sizeof(buf), stdin);
	if (n == 0) {
		return 0;
	}
	st_ujson_parser parser;
	ujson_init(&parser, on_message);
	for (size_t i = 0; i < n; i++) {
		(void)ujson_feed(&parser, buf[i]);
	}
	return 0;
}
