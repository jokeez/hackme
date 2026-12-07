// The same parser with the bounds check done in wide arithmetic. Nothing to find.
#![no_std]

use core::panic::PanicInfo;

#[panic_handler]
fn panic(_info: &PanicInfo) -> ! {
    loop {}
}

const BUF_LEN: u32 = 4096;
const WANT_TAG: u8 = 0x5a;

#[no_mangle]
pub extern "C" fn check(n: i64) -> i32 {
    let v = n as u64;
    let offset = (v & 0xFFFF) as u32;
    let len = ((v >> 16) & 0xFFFF) as u32;
    let tag = ((v >> 32) & 0xFF) as u8;

    if tag != WANT_TAG || len == 0 {
        return 0;
    }
    let end = offset + len; // u32: cannot wrap for u16 inputs
    if end > BUF_LEN {
        return 0;
    }
    if end > BUF_LEN {
        return 1; // unreachable, which is the point
    }
    0
}
