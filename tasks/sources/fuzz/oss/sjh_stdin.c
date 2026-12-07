#define SJ_IMPL
#include <stdio.h>
#include <string.h>
#include "sj.h"

int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) {
		return 0;
	}
	sj_Reader r = sj_reader(buf, n);
	sj_Value root = sj_read(&r);
	if (root.type == SJ_OBJECT) {
		sj_Value key, val;
		while (sj_iter_object(&r, root, &key, &val)) {
		}
	} else if (root.type == SJ_ARRAY) {
		sj_Value val;
		while (sj_iter_array(&r, root, &val)) {
		}
	}
	return 0;
}
