// A guard that models a real bug class, not a toy condition: CWE-190 feeding CWE-125.
//
// The code under test parses a record header out of a 4096-byte buffer — a 2-byte
// offset, a 2-byte length and a 1-byte tag — and validates the span before reading it.
// The validation is written in the same width as the fields, so offset + len wraps and a
// span that is far outside the buffer passes the check.
//
// check returns 1 for exactly the inputs where the bounds check says yes and the real
// access would read out of bounds.
#![no_std]

use core::panic::PanicInfo;

#[panic_handler]
fn panic(_info: &PanicInfo) -> ! {
    loop {}
}

const BUF_LEN: u16 = 4096;
const WANT_TAG: u8 = 0x5a;

#[no_mangle]
pub extern "C" fn check(n: i64) -> i32 {
    let v = n as u64;
    let offset = (v & 0xFFFF) as u16;
    let len = ((v >> 16) & 0xFFFF) as u16;
    let tag = ((v >> 32) & 0xFF) as u8;

    // Only this record type reaches the vulnerable reader.
    if tag != WANT_TAG {
        return 0;
    }
    // An empty span is never read.
    if len == 0 {
        return 0;
    }

    // The bounds check as the vulnerable code writes it: same width as the fields.
    let end_narrow = offset.wrapping_add(len);
    if end_narrow > BUF_LEN {
        return 0; // rejected, correctly
    }

    // What the read actually does, in arithmetic wide enough to be honest.
    let end_wide = offset as u32 + len as u32;
    if end_wide > BUF_LEN as u32 {
        return 1; // accepted by the check, out of bounds in fact
    }
    0
}
