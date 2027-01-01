//! Turns audio into text for the Escuta on Linux. It has no network, writes no
//! file and keeps nothing: audio comes from stdin and events go to stdout.
//!
//! Each frame on stdin is a track (1 byte), a sample count (u32, little
//! endian) and that many 16-bit samples, mono at 16 kHz. A count of zero ends
//! the track, and the next frame starts it over. Each line on stdout is
//! `{"track":N,"final":bool,"events":[...]}`.
use std::ffi::{CStr, CString, c_char};
use std::io::{self, BufReader, Read, Write};
use std::ptr;

extern crate tinyasr as _;

#[repr(C)]
struct Models {
    _private: [u8; 0],
}
#[repr(C)]
struct Session {
    _private: [u8; 0],
}

unsafe extern "C" {
    fn tinyasr_load_file(asr: *const c_char, vad: *const c_char, err: *mut c_char, len: usize) -> *mut Models;
    fn tinyasr_set_threads(m: *mut Models, n: u32);
    fn tinyasr_session_new(m: *const Models, lang: *const c_char, clock: Option<extern "C" fn() -> f64>, beam: u32, low_cpu: i32, err: *mut c_char, len: usize) -> *mut Session;
    fn tinyasr_session_set_context(s: *mut Session, title: *const c_char, description: *const c_char, caption: *const c_char, score: f32);
    fn tinyasr_session_push(s: *mut Session, pcm: *const f32, n: usize) -> *const c_char;
    fn tinyasr_session_finish(s: *mut Session) -> *const c_char;
    fn tinyasr_session_free(s: *mut Session);
}

const TRACKS: usize = 2;
const MAX_SAMPLES: usize = 16000 * 10;

fn fail(message: &str) -> ! {
    eprintln!("{message}");
    std::process::exit(1)
}

fn reason(err: &[c_char]) -> String {
    unsafe { CStr::from_ptr(err.as_ptr()) }.to_string_lossy().into_owned()
}

fn emit(out: &mut impl Write, track: usize, last: bool, events: *const c_char) {
    let text = if events.is_null() { "[]".into() } else { unsafe { CStr::from_ptr(events) }.to_string_lossy() };
    if text == "[]" && !last {
        return;
    }
    // The reader is gone when the controller stops. Then there is no work left.
    if writeln!(out, "{{\"track\":{track},\"final\":{last},\"events\":{text}}}").and_then(|_| out.flush()).is_err() {
        std::process::exit(0)
    }
}

fn main() {
    let args: Vec<CString> = std::env::args().skip(1).filter_map(|a| CString::new(a).ok()).collect();
    let [asr, vad, lang, terms] = args.as_slice() else { fail("uso: escuta-asr MODELO VAD IDIOMA TERMOS") };
    let mut err = [0 as c_char; 512];
    let models = unsafe { tinyasr_load_file(asr.as_ptr(), vad.as_ptr(), err.as_mut_ptr(), err.len()) };
    if models.is_null() {
        fail(&reason(&err))
    }
    unsafe { tinyasr_set_threads(models, 2) };
    let mut sessions: [*mut Session; TRACKS] = [ptr::null_mut(); TRACKS];
    let mut input = BufReader::new(io::stdin().lock());
    let mut out = io::stdout().lock();
    if writeln!(out, "{{\"ready\":true}}").and_then(|_| out.flush()).is_err() {
        return;
    }
    let mut head = [0u8; 5];
    while input.read_exact(&mut head).is_ok() {
        let track = head[0] as usize;
        let count = u32::from_le_bytes([head[1], head[2], head[3], head[4]]) as usize;
        if track >= TRACKS || count > MAX_SAMPLES {
            fail("quadro de áudio inválido")
        }
        if count == 0 {
            let s = std::mem::replace(&mut sessions[track], ptr::null_mut());
            let events = if s.is_null() { ptr::null() } else { unsafe { tinyasr_session_finish(s) } };
            emit(&mut out, track, true, events);
            unsafe { tinyasr_session_free(s) };
            continue;
        }
        let mut bytes = vec![0u8; count * 2];
        if input.read_exact(&mut bytes).is_err() {
            break;
        }
        let pcm: Vec<f32> = bytes.chunks_exact(2).map(|b| i16::from_le_bytes([b[0], b[1]]) as f32 / 32768.0).collect();
        if sessions[track].is_null() {
            let s = unsafe { tinyasr_session_new(models, lang.as_ptr(), None, 0, 0, err.as_mut_ptr(), err.len()) };
            if s.is_null() {
                fail(&reason(&err))
            }
            if !terms.is_empty() {
                unsafe { tinyasr_session_set_context(s, ptr::null(), terms.as_ptr(), ptr::null(), 0.0) };
            }
            sessions[track] = s;
        }
        emit(&mut out, track, false, unsafe { tinyasr_session_push(sessions[track], pcm.as_ptr(), pcm.len()) });
    }
}
