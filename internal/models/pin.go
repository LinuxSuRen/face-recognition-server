package models

// Pinned identity of the two OpenCV Zoo artifacts. The digests come from the
// git-lfs pointers committed in opencv/opencv_zoo (oid sha256), which pin the
// exact bytes independent of the CDN or mirror serving them, so a tampered or
// rotated file is rejected instead of loaded.
const (
	// detectorSHA256 / detectorSize describe face_detection_yunet_2023mar.onnx.
	detectorSHA256 = "8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4"
	detectorSize   = 232589

	// recognizerSHA256 / recognizerSize describe face_recognition_sface_2021dec.onnx.
	recognizerSHA256 = "0ba9fbfa01b5270c96627c4ef784da859931e02f04419c829e83484087c34e79"
	recognizerSize   = 38696353

	// eyeStateSHA256 / eyeStateSize describe open_closed_eye.onnx from the
	// Apache-2.0 licensed OpenVINO Open Model Zoo (open-closed-eye-0001,
	// trained on the MRL Eye Dataset). Outputs are softmax [closed, open].
	eyeStateSHA256 = "4daa100034482525a26c9afb9297c16580a531189e66e3d2b2ac7d32becfd593"
	eyeStateSize   = 46164

	// personDetectorSHA256 / personDetectorSize describe the Apache-2.0
	// licensed opencv_zoo YOLOX (object_detection_yolox_2022nov.onnx).
	personDetectorSHA256 = "c5c2d13e59ae883e6af3b45daea64af4833a4951c92d116ec270d9ddbe998063"
	personDetectorSize   = 35858002

	// personReidSHA256 / personReidSize describe the Apache-2.0 licensed
	// ViT-Tiny person re-identification ONNX
	// (obendidi/reid-vit-tiny-ONNX, onnx/model.onnx, FP32).
	personReidSHA256 = "d962c772a09802ea5b56f421211bc95f883ec6f8ae06ff00402f8f1214ce710a"
	personReidSize   = 22534916
)
