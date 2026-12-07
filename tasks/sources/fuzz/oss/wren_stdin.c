#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "wren.h"

int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) {
		return 0;
	}
	buf[n] = '\0';
	WrenConfiguration config;
	wrenInitConfiguration(&config);
	WrenVM *vm = wrenNewVM(&config);
	if (!vm) {
		return 0;
	}
	(void)wrenInterpret(vm, "fuzz", buf);
	wrenFreeVM(vm);
	return 0;
}
