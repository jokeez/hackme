#include <stdio.h>
#include <string.h>
#include "xchange.h"
#include "xjson.h"

int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) {
		return 0;
	}
	buf[n] = '\0';
	char *pos = buf;
	XStructure *parsed = xjsonParseString(buf, &pos);
	if (parsed) {
		xDestroyStruct(parsed);
	}
	return 0;
}
