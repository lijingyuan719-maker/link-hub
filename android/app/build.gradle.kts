plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "io.meshpilot.app"
    compileSdk = 34

    defaultConfig {
        applicationId = "io.meshpilot.app"
        minSdk = 26
        targetSdk = 34
        versionCode = 12
        versionName = "1.0.11"
        ndk {
            abiFilters += "arm64-v8a"
        }
    }

    buildTypes {
        release {
            // 测试与个人直装统一复用 debug 签名，避免构建环境差异
            signingConfig = signingConfigs.getByName("debug")
            isMinifyEnabled = false
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }
}

dependencies {
    implementation(files("libs/sherpa-onnx-2.0.4.aar"))
}
