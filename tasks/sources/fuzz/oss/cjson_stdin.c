#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "cJSON.h"

int main(void) {
	static char buf[65536];
	size_t n = fread(buf, 1, sizeof(buf), stdin);
	if (n == 0) {
		return 0;
	}
	/* Length-aware parse: a trailing NUL would hide over-reads past the input. */
	cJSON *j = cJSON_ParseWithLength(buf, n);
	if (j) {
		cJSON_Delete(j);
	}
	return 0;
}
