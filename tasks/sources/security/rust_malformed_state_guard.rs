#![no_std]

use core::panic::PanicInfo;

#[panic_handler]
fn panic(_info: &PanicInfo) -> ! {
    loop {}
}

#[no_mangle]
pub extern "C" fn check(n: i64) -> i32 {
    // Narrow Dig invariant: accept only a well-formed state word.
    //   bits 0-7   version == 1
    //   bits 8-11  kind in 1..=4
    //   bits 12-19 payload_len in 1..=48
    //   bits 20-63 reserved == 0
    // Returns 1 when the word is well-formed, 0 when it is malformed.
    // Any other i32 is not a legal answer and must fail closed at the node.
    let u = n as u64;
    let version = (u & 0xFF) as u8;
    let kind = ((u >> 8) & 0x0F) as u8;
    let plen = ((u >> 12) & 0xFF) as u8;
    let reserved = u >> 20;
    if version == 1 && kind >= 1 && kind <= 4 && plen >= 1 && plen <= 48 && reserved == 0 {
        1
    } else {
        0
    }
}
