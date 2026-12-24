fn main() {
    // `cargo check` / `cargo test` in debug mode compile against devUrl, but a
    // release build embeds `../dist`. Keep the directory present so a clean
    // checkout can still type-check the Rust shell before `pnpm build` runs.
    let manifest_dir = std::path::PathBuf::from(std::env::var("CARGO_MANIFEST_DIR").expect("CARGO_MANIFEST_DIR"));
    let dist_dir = manifest_dir.join("../dist");
    if !dist_dir.exists() {
        let _ = std::fs::create_dir_all(&dist_dir);
        let _ = std::fs::write(
            dist_dir.join("index.html"),
            "<!doctype html><html><body>Run `pnpm build` in app/ to generate the production frontend.</body></html>",
        );
    }
    tauri_build::build()
}
