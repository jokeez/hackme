#define STB_IMAGE_IMPLEMENTATION
#define STBI_NO_THREAD_LOCALS
#include <stdio.h>
#include <stdlib.h>
#include "stb_image.h"

int main(void) {
	static unsigned char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n < 4) {
		return 0;
	}
	int w = 0, h = 0, comp = 0;
	unsigned char *img = stbi_load_from_memory(buf, (int)n, &w, &h, &comp, 0);
	if (img) {
		stbi_image_free(img);
	}
	return 0;
}
