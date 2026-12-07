#include <stdio.h>
#include <stdint.h>
#include <string.h>
#include "jes.h"

#ifndef JES_FUZZ_NODES
#define JES_FUZZ_NODES 512
#endif

int main(void) {
	static char json[65537];
	static uint8_t workspace[JES_REQUIRED_SIZE(JES_FUZZ_NODES)];
	size_t n = fread(json, 1, 65536, stdin);
	if (n == 0) {
		return 0;
	}
	struct jes_context *ctx = jes_init_ex(workspace, sizeof(workspace), JES_SEARCH_LINEAR);
	if (!ctx) {
		return 0;
	}
	(void)jes_load(ctx, json, n);
	return 0;
}
