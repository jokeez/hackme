#include <stdio.h>
#include <stdint.h>
#include <string.h>
#include "gps.h"

int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) {
		return 0;
	}
	buf[n] = '\0';
	gps_parsed_data_t data;
	gps_protocol_and_message match;
	memset(&data, 0, sizeof(data));
	memset(&match, 0, sizeof(match));
	if (gps_match_message(&match, buf, GPS_PROTOCOL_TYPE_NMEA) == 0) {
		(void)gps_parse_buffer(&data, &match, buf, 0);
	} else if (gps_match_message(&match, buf, GPS_PROTOCOL_TYPE_UBX) == 0) {
		(void)gps_parse_buffer(&data, &match, buf, 0);
	}
	return 0;
}
