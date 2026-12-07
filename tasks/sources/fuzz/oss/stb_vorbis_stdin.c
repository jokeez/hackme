#define STB_VORBIS_HEADER_ONLY
#include "stb_vorbis.c"
#undef STB_VORBIS_HEADER_ONLY
#include "stb_vorbis.c"
#include <stdio.h>
#include <stdlib.h>

int main(void) {
	static unsigned char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n < 4) {
		return 0;
	}
	int err = 0;
	stb_vorbis *v = stb_vorbis_open_memory(buf, (int)n, &err, NULL);
	if (!v) {
		return 0;
	}
	float **output = NULL;
	int channels = 0;
	for (int i = 0; i < 32; i++) {
		int samples = stb_vorbis_get_frame_float(v, &channels, &output);
		if (samples <= 0) {
			break;
		}
		(void)channels;
		(void)output;
	}
	stb_vorbis_close(v);
	return 0;
}
