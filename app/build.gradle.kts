plugins {
    id("com.android.application") version "8.13.2"
    id("org.jetbrains.kotlin.android") version "2.2.21"
}

val gatewaySources = rootProject.layout.projectDirectory.dir("gateway")
val goExecutable = providers.gradleProperty("goExecutable").orElse("go")
val gatewayLibs = layout.buildDirectory.dir("generated/gateway/libs")
val gatewayBinary = gatewayLibs.map { it.file("arm64-v8a/libandroid_mcp_gateway.so") }

val buildGateway by tasks.registering(Exec::class) {
    workingDir(gatewaySources)
    inputs.property("goExecutable", goExecutable)
    inputs.files(fileTree(gatewaySources) {
        include("**/*.go", "go.mod", "go.sum")
        exclude("**/*_test.go")
    }).withPathSensitivity(PathSensitivity.RELATIVE)
    outputs.file(gatewayBinary)
    environment("GOOS", "android")
    environment("GOARCH", "arm64")
    environment("CGO_ENABLED", "0")
    commandLine(
        goExecutable.get(), "build", "-mod=readonly", "-trimpath",
        "-o", gatewayBinary.get().asFile.absolutePath, ".",
    )
    doFirst { gatewayBinary.get().asFile.parentFile.mkdirs() }
}

android {
    namespace = "com.example.agentdock"
    compileSdk = 36
    buildToolsVersion = "36.0.0"

    defaultConfig {
        // Upgrades use this installed identity to retain data and Android permissions.
        applicationId = "com.example.androidmcpgateway"
        minSdk = 28
        targetSdk = 36
        versionCode = 7
        versionName = "0.3.4"
        ndk { abiFilters += "arm64-v8a" }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    sourceSets.getByName("main").jniLibs.srcDir(gatewayLibs)
    packaging {
        jniLibs {
            // Android extracts this executable to ApplicationInfo.nativeLibraryDir.
            useLegacyPackaging = true
            keepDebugSymbols += "**/libandroid_mcp_gateway.so"
        }
    }
}

kotlin { jvmToolchain(17) }

tasks.named("preBuild") { dependsOn(buildGateway) }
