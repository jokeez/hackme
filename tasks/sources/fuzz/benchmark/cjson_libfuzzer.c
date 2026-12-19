#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include "cJSON.h"

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
	if (size > 65536) {
		size = 65536;
	}
	/* Do not append a NUL. cJSON_ParseWithLength must honor the exact byte count. */
	cJSON *j = cJSON_ParseWithLength((const char *)data, size);
	if (j) {
		cJSON_Delete(j);
	}
	return 0;
}
