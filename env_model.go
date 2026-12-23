package main

// Kubernetes API JSON models used for resolving container environment variables.

type kubeMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	UID               string            `json:"uid"`
	DeletionTimestamp *string           `json:"deletionTimestamp"`
	Labels            map[string]string `json:"labels"`
	Annotations       map[string]string `json:"annotations"`
}

type kubeEnvRef struct {
	Name     string `json:"name"`
	Optional *bool  `json:"optional"`
}

type kubeEnvKeyRef struct {
	Name     string `json:"name"`
	Key      string `json:"key"`
	Optional *bool  `json:"optional"`
}

type kubeFieldRef struct {
	FieldPath string `json:"fieldPath"`
}

type kubeResourceFieldRef struct {
	ContainerName string `json:"containerName"`
	Resource      string `json:"resource"`
	Divisor       string `json:"divisor"`
}

type kubeEnvVarSource struct {
	ConfigMapKeyRef  *kubeEnvKeyRef        `json:"configMapKeyRef"`
	SecretKeyRef     *kubeEnvKeyRef        `json:"secretKeyRef"`
	FieldRef         *kubeFieldRef         `json:"fieldRef"`
	ResourceFieldRef *kubeResourceFieldRef `json:"resourceFieldRef"`
}

type kubeEnvVar struct {
	Name      string            `json:"name"`
	Value     string            `json:"value"`
	ValueFrom *kubeEnvVarSource `json:"valueFrom"`
}

type kubeEnvFrom struct {
	Prefix       string      `json:"prefix"`
	ConfigMapRef *kubeEnvRef `json:"configMapRef"`
	SecretRef    *kubeEnvRef `json:"secretRef"`
}

type kubeResources struct {
	Limits   map[string]string `json:"limits"`
	Requests map[string]string `json:"requests"`
}

type kubeEnvContainer struct {
	Name      string        `json:"name"`
	Env       []kubeEnvVar  `json:"env"`
	EnvFrom   []kubeEnvFrom `json:"envFrom"`
	Resources kubeResources `json:"resources"`
}

type kubePodSpec struct {
	NodeName           string             `json:"nodeName"`
	ServiceAccountName string             `json:"serviceAccountName"`
	Containers         []kubeEnvContainer `json:"containers"`
}

type kubePodIP struct {
	IP string `json:"ip"`
}

type kubePodStatus struct {
	Phase  string      `json:"phase"`
	HostIP string      `json:"hostIP"`
	PodIP  string      `json:"podIP"`
	PodIPs []kubePodIP `json:"podIPs"`
}

type kubePodObj struct {
	Metadata kubeMeta      `json:"metadata"`
	Spec     kubePodSpec   `json:"spec"`
	Status   kubePodStatus `json:"status"`
}

type kubePodList struct {
	Items []kubePodObj `json:"items"`
}

type kubePodTemplate struct {
	Metadata kubeMeta    `json:"metadata"`
	Spec     kubePodSpec `json:"spec"`
}

type kubeWorkloadSpec struct {
	Template kubePodTemplate `json:"template"`
}

type kubeWorkloadObj struct {
	Metadata kubeMeta         `json:"metadata"`
	Spec     kubeWorkloadSpec `json:"spec"`
}

type kubeWorkloadList struct {
	Items []kubeWorkloadObj `json:"items"`
}

type kubeConfigMapObj struct {
	Data map[string]string `json:"data"`
}

type kubeSecretObj struct {
	Data       map[string]string `json:"data"`
	StringData map[string]string `json:"stringData"`
}

// Domain models and Bubble Tea messages for .env export.

type envTarget struct {
	itemName  string
	source    string
	isPod     bool
	meta      kubeMeta
	podSpec   kubePodSpec
	podStatus kubePodStatus
}

type envEntry struct {
	key string
	val string
}

type envResult struct {
	itemName  string
	source    string
	container string
	ctx       string
	ns        string
	entries   []envEntry
	warnings  []string
}

type cachedEnvSource struct {
	data     map[string]string
	binary   map[string]int
	err      error
	notFound bool
}

type kubeQuantitySuffix struct {
	sym string
	num int64
	den int64
}

type envTargetMsg struct {
	s      scope
	target *envTarget
}

type envReadyMsg struct {
	s      scope
	result *envResult
	err    error
}
