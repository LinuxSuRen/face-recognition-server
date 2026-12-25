# Downloads the YuNet (face detection) and SFace (face recognition) models
# from the Apache-2.0 licensed opencv_zoo repository, plus the Apache-2.0
# OpenVINO open-closed-eye eye-state classifier.
param(
    [string]$OutputDir = "models"
)

$ErrorActionPreference = "Stop"
$models = @(
    @{
        Url = "https://github.com/opencv/opencv_zoo/raw/main/models/face_detection_yunet/face_detection_yunet_2023mar.onnx"
        Name = "face_detection_yunet.onnx"
    },
    @{
        Url = "https://github.com/opencv/opencv_zoo/raw/main/models/face_recognition_sface/face_recognition_sface_2021dec.onnx"
        Name = "face_recognition_sface.onnx"
    },
    @{
        Url = "https://storage.openvinotoolkit.org/repositories/open_model_zoo/public/2022.1/open-closed-eye-0001/open_closed_eye.onnx"
        Name = "open_closed_eye.onnx"
    },
    @{
        Url = "https://github.com/opencv/opencv_zoo/raw/main/models/object_detection_yolox/object_detection_yolox_2022nov.onnx"
        Name = "object_detection_yolox_2022nov.onnx"
    },
    @{
        Url = "https://huggingface.co/obendidi/reid-vit-tiny-ONNX/resolve/a8b6bfced2ddd201134ef5b5ce43e74eac997dec/onnx/model.onnx"
        Name = "person_reid_vit_tiny.onnx"
    }
)

New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
foreach ($model in $models) {
    $target = Join-Path $OutputDir $model.Name
    if (Test-Path $target) {
        Write-Host "skip existing $($model.Name)"
        continue
    }
    $attempt = 0
    while ($true) {
        $attempt++
        try {
            Write-Host "downloading $($model.Name) (attempt $attempt)"
            Invoke-WebRequest -Uri $model.Url -OutFile $target -UseBasicParsing
            break
        }
        catch {
            if ($attempt -ge 5) {
                throw
            }
            Start-Sleep -Seconds ([math]::Min(15, $attempt * 3))
        }
    }
    $hash = (Get-FileHash -Algorithm SHA256 $target).Hash.ToLowerInvariant()
    Write-Host "$($model.Name) sha256=$hash"
}
Write-Host "models ready in $OutputDir"
