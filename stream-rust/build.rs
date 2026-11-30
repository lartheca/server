fn main() -> Result<(), Box<dyn std::error::Error>> {
    let proto_root = "../contracts/protobuf";
    let proto = "../contracts/protobuf/lartheca/engine/v1/engine.proto";
    println!("cargo:rerun-if-changed={proto}");
    tonic_prost_build::configure()
        .build_client(false)
        .compile_protos(&[proto], &[proto_root])?;
    Ok(())
}
