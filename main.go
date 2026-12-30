/*
  甲骨文云API文档
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/

  实例:
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/Instance/
  VCN:
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/Vcn/
  Subnet:
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/Subnet/
  VNIC:
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/Vnic/
  VnicAttachment:
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/VnicAttachment/
  私有IP
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/PrivateIp/
  公共IP
  https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/PublicIp/

  获取可用性域
  https://docs.oracle.com/en-us/iaas/api/#/en/identity/20160918/AvailabilityDomain/ListAvailabilityDomains
*/
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/ioutil"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/oracle/oci-go-sdk/v54/common"
	"github.com/oracle/oci-go-sdk/v54/computeinstanceagent"
	"github.com/oracle/oci-go-sdk/v54/core"
	"github.com/oracle/oci-go-sdk/v54/example/helpers"
	"github.com/oracle/oci-go-sdk/v54/identity"
	"github.com/oracle/oci-go-sdk/v54/limits"
	"github.com/oracle/oci-go-sdk/v54/usageapi"
	"gopkg.in/ini.v1"
)

const (
	defConfigFilePath = "./oci-help.ini"
	IPsFilePrefix     = "IPs"
)

var (
	configFilePath      string
	provider            common.ConfigurationProvider
	computeClient       core.ComputeClient
	networkClient       core.VirtualNetworkClient
	storageClient       core.BlockstorageClient
	identityClient      identity.IdentityClient
	ctx                 context.Context = context.Background()
	oracleSections      []*ini.Section
	oracleSection       *ini.Section
	oracleSectionName   string
	oracle              Oracle
	instanceBaseSection *ini.Section
	instance            Instance
	proxy               string
	token               string
	chat_id             string
	cmd                 string
	sendMessageUrl      string
	editMessageUrl      string
	EACH                bool
	availabilityDomains []identity.AvailabilityDomain
	stdinReader         = bufio.NewReader(os.Stdin)

	// 终端颜色变量（在不支持 ANSI 的 Windows 传统 cmd 中自动清空，避免 □[1;32m 乱码）
	cReset  = "\033[0m"
	cRed    = "\033[1;31m"
	cGreen  = "\033[1;32m"
	cYellow = "\033[1;33m"
	cCyan   = "\033[1;36m"
)

type Oracle struct {
	User         string `ini:"user"`
	Fingerprint  string `ini:"fingerprint"`
	Tenancy      string `ini:"tenancy"`
	Region       string `ini:"region"`
	Key_file     string `ini:"key_file"`
	Key_password string `ini:"key_password"`
}

type Instance struct {
	AvailabilityDomain     string  `ini:"availabilityDomain"`
	SSH_Public_Key         string  `ini:"ssh_authorized_key"`
	VcnDisplayName         string  `ini:"vcnDisplayName"`
	SubnetDisplayName      string  `ini:"subnetDisplayName"`
	Shape                  string  `ini:"shape"`
	OperatingSystem        string  `ini:"OperatingSystem"`
	OperatingSystemVersion string  `ini:"OperatingSystemVersion"`
	InstanceDisplayName    string  `ini:"instanceDisplayName"`
	Ocpus                  float32 `ini:"cpus"`
	MemoryInGBs            float32 `ini:"memoryInGBs"`
	Burstable              string  `ini:"burstable"`
	BootVolumeSizeInGBs    int64   `ini:"bootVolumeSizeInGBs"`
	Sum                    int32   `ini:"sum"`
	Each                   int32   `ini:"each"`
	Retry                  int32   `ini:"retry"`
	CloudInit              string  `ini:"cloud-init"`
	MinTime                int32   `ini:"minTime"`
	MaxTime                int32   `ini:"maxTime"`
}

type Message struct {
	OK          bool `json:"ok"`
	Result      `json:"result"`
	ErrorCode   int    `json:"error_code"`
	Description string `json:"description"`
}
type Result struct {
	MessageId int `json:"message_id"`
}

func main() {
	initConsoleColors()
	flag.StringVar(&configFilePath, "config", defConfigFilePath, "配置文件路径")
	flag.StringVar(&configFilePath, "c", defConfigFilePath, "配置文件路径")
	flag.Parse()

	cfg, err := ini.Load(configFilePath)
	if err != nil {
		printlnErr("加载配置文件失败 ("+configFilePath+")", err.Error())
		pauseOnWindowsExit()
		return
	}
	defSec := cfg.Section(ini.DefaultSection)
	proxy = defSec.Key("proxy").Value()
	token = defSec.Key("token").Value()
	chat_id = defSec.Key("chat_id").Value()
	cmd = defSec.Key("cmd").Value()
	if defSec.HasKey("EACH") {
		EACH, _ = defSec.Key("EACH").Bool()
	} else {
		EACH = true
	}
	sendMessageUrl = "https://api.telegram.org/bot" + token + "/sendMessage"
	editMessageUrl = "https://api.telegram.org/bot" + token + "/editMessageText"
	rand.Seed(time.Now().UnixNano())

	sections := cfg.Sections()
	oracleSections = []*ini.Section{}
	for _, sec := range sections {
		if len(sec.ParentKeys()) == 0 {
			user := sec.Key("user").Value()
			fingerprint := sec.Key("fingerprint").Value()
			tenancy := sec.Key("tenancy").Value()
			region := sec.Key("region").Value()
			key_file := sec.Key("key_file").Value()
			if user != "" && fingerprint != "" && tenancy != "" && region != "" && key_file != "" {
				oracleSections = append(oracleSections, sec)
			}
		}
	}
	if len(oracleSections) == 0 {
		fmt.Printf("%s未找到正确的配置信息, 请参考链接文档配置相关信息。链接: https://github.com/lemoex/oci-help%s\n", cRed, cReset)
		pauseOnWindowsExit()
		return
	}
	instanceBaseSection = cfg.Section("INSTANCE")

	listOracleAccount()
}

func listOracleAccount() {
	if len(oracleSections) == 1 {
		oracleSection = oracleSections[0]
	} else {
		fmt.Printf("\n" + cGreen + "%s" + cReset + "\n\n", "欢迎使用甲骨文实例管理工具")
		fmt.Printf("%s  %s\n", padRight("序号", 6), "账号")
		fmt.Println("----------------------------------------")
		for i, section := range oracleSections {
			fmt.Printf("%s  %s\n", padRight(strconv.Itoa(i+1), 6), section.Name())
		}
		fmt.Println("----------------------------------------")
		fmt.Println("提示: 输入 oci 批量创建 | 输入 ip 导出全部账号IP | 直接回车退出")
		var input string
		var index int
		for {
			fmt.Print("请输入账号对应的序号进入相关操作: ")
			input = readLine()
			if input == "" {
				return
			}
			if strings.EqualFold(input, "oci") {
				multiBatchLaunchInstances()
				listOracleAccount()
				return
			} else if strings.EqualFold(input, "ip") {
				multiBatchListInstancesIp()
				listOracleAccount()
				return
			}
			index, _ = strconv.Atoi(input)
			if 0 < index && index <= len(oracleSections) {
				break
			} else {
				index = 0
				input = ""
				fmt.Printf(cRed + "错误! 请输入正确的序号" + cReset + "\n")
			}
		}
		oracleSection = oracleSections[index-1]
	}

	var err error
	//ctx = context.Background()
	err = initVar(oracleSection)
	if err != nil {
		return
	}
	// 获取可用性域
	fmt.Println("正在获取可用性域...")
	availabilityDomains, err = ListAvailabilityDomains()
	if err != nil {
		printlnErr("获取可用性域失败", err.Error())
		pauseOnWindowsExit()
		return
	}

	//getUsers()

	showMainMenu()
}

func initVar(oracleSec *ini.Section) (err error) {
	oracleSectionName = oracleSec.Name()
	oracle = Oracle{}
	err = oracleSec.MapTo(&oracle)
	if err != nil {
		printlnErr("解析账号相关参数失败", err.Error())
		return
	}
	provider, err = getProvider(oracle)
	if err != nil {
		printlnErr("获取 Provider 失败", err.Error())
		return
	}

	computeClient, err = core.NewComputeClientWithConfigurationProvider(provider)
	if err != nil {
		printlnErr("创建 ComputeClient 失败", err.Error())
		return
	}
	setProxyOrNot(&computeClient.BaseClient)
	networkClient, err = core.NewVirtualNetworkClientWithConfigurationProvider(provider)
	if err != nil {
		printlnErr("创建 VirtualNetworkClient 失败", err.Error())
		return
	}
	setProxyOrNot(&networkClient.BaseClient)
	storageClient, err = core.NewBlockstorageClientWithConfigurationProvider(provider)
	if err != nil {
		printlnErr("创建 BlockstorageClient 失败", err.Error())
		return
	}
	setProxyOrNot(&storageClient.BaseClient)
	identityClient, err = identity.NewIdentityClientWithConfigurationProvider(provider)
	if err != nil {
		printlnErr("创建 IdentityClient 失败", err.Error())
		return
	}
	setProxyOrNot(&identityClient.BaseClient)
	return
}

func showMainMenu() {
	for {
		fmt.Printf("\n%s欢迎使用甲骨文实例管理工具%s\n(当前账号: %s | 区域: %s)\n\n", cGreen, cReset, oracleSection.Name(), oracle.Region)
		fmt.Printf("%s1.%s 查看实例 (多IP管理 / 免SSH远程命令)\n", cCyan, cReset)
		fmt.Printf("%s2.%s 创建实例\n", cCyan, cReset)
		fmt.Printf("%s3.%s 管理引导卷\n", cCyan, cReset)
		fmt.Printf("%s4.%s 安全列表 (防火墙端口管理)\n", cCyan, cReset)
		fmt.Printf("%s5.%s 预留公网IP池 (清理 / 换绑)\n", cCyan, cReset)
		fmt.Printf("%s6.%s 账号配额与剩余额度查询\n", cCyan, cReset)
		fmt.Printf("%s7.%s 当月账单费用查询\n", cCyan, cReset)
		if len(oracleSections) > 1 {
			fmt.Println("(输入 oci 批量创建 | ip 导出全部IP | 直接回车切换账号)")
		} else {
			fmt.Println("(输入 oci 批量创建 | ip 导出全部IP | 直接回车退出)")
		}
		fmt.Print("\n请输入序号进入相关操作: ")
		input := readLine()
		if strings.EqualFold(input, "oci") {
			batchLaunchInstances(oracleSection)
			continue
		} else if strings.EqualFold(input, "ip") {
			IPsFilePath := IPsFilePrefix + "-" + time.Now().Format("2006-01-02-150405.txt")
			batchListInstancesIp(IPsFilePath, oracleSection)
			pauseEnter("按回车键返回主菜单...")
			continue
		}
		num, _ := strconv.Atoi(input)
		switch num {
		case 1:
			listInstances()
			return
		case 2:
			listLaunchInstanceTemplates()
			return
		case 3:
			listBootVolumes()
			return
		case 4:
			manageSecurityLists()
		case 5:
			manageReservedPublicIps()
		case 6:
			showAccountLimits()
		case 7:
			showCurrentMonthCost()
		default:
			if input == "" {
				if len(oracleSections) > 1 {
					listOracleAccount()
				}
				return
			}
			fmt.Printf("%s输入错误，请输入 1~7 或直接回车。%s\n", cRed, cReset)
		}
	}
}

func listInstances() {
	fmt.Println("正在获取实例数据...")
	var instances []core.Instance
	var ins []core.Instance
	var nextPage *string
	var err error
	for {
		ins, nextPage, err = ListInstances(ctx, computeClient, nextPage)
		if err == nil {
			instances = append(instances, ins...)
		}
		if nextPage == nil || len(ins) == 0 {
			break
		}
	}

	if err != nil {
		printlnErr("获取失败, 回车返回上一级菜单.", err.Error())
		pauseEnter("")
		showMainMenu()
		return
	}
	if len(instances) == 0 {
		fmt.Printf("%s实例为空, 回车返回上一级菜单.%s\n", cGreen, cReset)
		pauseEnter("")
		showMainMenu()
		return
	}
	fmt.Printf("\n" + cGreen + "实例信息" + cReset + " \n(当前账号: %s)\n\n", oracleSection.Name())
	maxNameW := 16
	for _, ins := range instances {
		if w := strWidth(ptrStr(ins.DisplayName)); w > maxNameW {
			maxNameW = w
		}
	}
	if maxNameW > 26 {
		maxNameW = 26
	}
	fmt.Printf("%s  %s  %s  %s\n", padRight("序号", 4), padRight("名称", maxNameW), padRight("状态", 8), "配置")
	fmt.Println("------------------------------------------------------------------")
	for i, ins := range instances {
		name := truncateWidth(ptrStr(ins.DisplayName), maxNameW)
		state := strings.TrimSpace(getInstanceState(ins.LifecycleState))
		fmt.Printf("%s  %s  %s  %s\n", padRight(strconv.Itoa(i+1), 4), padRight(name, maxNameW), padRight(state, 8), ptrStr(ins.Shape))
	}
	fmt.Println("------------------------------------------------------------------")
	fmt.Printf("\n%sa: 启动全部  b: 停止全部  c: 重启全部  d: 终止全部  (回车返回)%s\n", cGreen, cReset)
	var input string
	var index int
	for {
		fmt.Print("请输入序号查看实例详细信息: ")
		input = readLine()
		if input == "" {
			showMainMenu()
			return
		}
		switch input {
		case "a":
			fmt.Printf("确定启动全部实例？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				for _, ins := range instances {
					_, err := instanceAction(ins.Id, core.InstanceActionActionStart)
					if err != nil {
						fmt.Printf(cRed + "实例 %s 启动失败." + cReset + " %s\n", *ins.DisplayName, err.Error())
					} else {
						fmt.Printf(cGreen + "实例 %s 启动成功." + cReset + "\n", *ins.DisplayName)
					}
				}
			} else {
				continue
			}
			time.Sleep(1 * time.Second)
			listInstances()
			return
		case "b":
			fmt.Printf("确定停止全部实例？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				for _, ins := range instances {
					_, err := instanceAction(ins.Id, core.InstanceActionActionSoftstop)
					if err != nil {
						fmt.Printf(cRed + "实例 %s 停止失败." + cReset + " %s\n", *ins.DisplayName, err.Error())
					} else {
						fmt.Printf(cGreen + "实例 %s 停止成功." + cReset + "\n", *ins.DisplayName)
					}
				}
			} else {
				continue
			}
			time.Sleep(1 * time.Second)
			listInstances()
			return
		case "c":
			fmt.Printf("确定重启全部实例？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				for _, ins := range instances {
					_, err := instanceAction(ins.Id, core.InstanceActionActionSoftreset)
					if err != nil {
						fmt.Printf(cRed + "实例 %s 重启失败." + cReset + " %s\n", *ins.DisplayName, err.Error())
					} else {
						fmt.Printf(cGreen + "实例 %s 重启成功." + cReset + "\n", *ins.DisplayName)
					}
				}
			} else {
				continue
			}
			time.Sleep(1 * time.Second)
			listInstances()
			return
		case "d":
			fmt.Printf("确定终止全部实例？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				for _, ins := range instances {
					err := terminateInstance(ins.Id)
					if err != nil {
						fmt.Printf(cRed + "实例 %s 终止失败." + cReset + " %s\n", *ins.DisplayName, err.Error())
					} else {
						fmt.Printf(cGreen + "实例 %s 终止成功." + cReset + "\n", *ins.DisplayName)
					}
				}
			} else {
				continue
			}
			time.Sleep(1 * time.Second)
			listInstances()
			return
		}
		index, _ = strconv.Atoi(input)
		if 0 < index && index <= len(instances) {
			break
		} else {
			input = ""
			index = 0
			fmt.Printf(cRed + "错误! 请输入正确的序号" + cReset + "\n")
		}
	}
	instanceDetails(instances[index-1].Id)
}

func instanceDetails(instanceId *string) {
	for {
		fmt.Println("正在获取实例详细信息...")
		instance, err := getInstance(instanceId)
		if err != nil {
			fmt.Printf(cRed + "获取实例详细信息失败, 回车返回上一级菜单." + cReset)
			readLine()
			listInstances()
			return
		}
		vnics, err := getInstanceVnics(instanceId)
		if err != nil {
			fmt.Printf(cRed + "获取实例VNIC失败, 回车返回上一级菜单." + cReset)
			readLine()
			listInstances()
			return
		}
		var publicIps = make([]string, 0)
		var strPublicIps string
		if err != nil {
			strPublicIps = err.Error()
		} else {
			for _, vnic := range vnics {
				if vnic.PublicIp != nil {
					publicIps = append(publicIps, *vnic.PublicIp)
				}
			}
			strPublicIps = strings.Join(publicIps, ",")
		}

		fmt.Printf("\n%s实例详细信息%s\n(当前账号: %s)\n\n", cGreen, cReset, oracleSection.Name())
		fmt.Println("----------------------------------------")
		fmt.Printf("名称: %s\n", ptrStr(instance.DisplayName))
		fmt.Printf("状态: %s\n", strings.TrimSpace(getInstanceState(instance.LifecycleState)))
		var privateIps = make([]string, 0)
		for _, vnic := range vnics {
			if vnic.PrivateIp != nil && *vnic.PrivateIp != "" {
				privateIps = append(privateIps, *vnic.PrivateIp)
			}
		}
		fmt.Printf("公共IP(主): %s\n", strPublicIps)
		fmt.Printf("内网IP(主): %s\n", strings.Join(privateIps, ","))
		fmt.Printf("可用性域: %s\n", ptrStr(instance.AvailabilityDomain))
		fmt.Printf("配置: %s\n", ptrStr(instance.Shape))
		if instance.ShapeConfig != nil {
			fmt.Printf("OCPU计数: %s\n", ptrFloat32(instance.ShapeConfig.Ocpus))
			fmt.Printf("网络带宽(Gbps): %s\n", ptrFloat32(instance.ShapeConfig.NetworkingBandwidthInGbps))
			fmt.Printf("内存(GB): %s\n\n", ptrFloat32(instance.ShapeConfig.MemoryInGBs))
		} else {
			fmt.Println()
		}
		if instance.AgentConfig != nil {
			fmt.Println("Oracle Cloud Agent 插件配置情况")
			fmt.Printf("监控插件已禁用?: %s\n", ptrBool(instance.AgentConfig.IsMonitoringDisabled))
			fmt.Printf("管理插件已禁用?: %s\n", ptrBool(instance.AgentConfig.IsManagementDisabled))
			fmt.Printf("所有插件均已禁用?: %s\n", ptrBool(instance.AgentConfig.AreAllPluginsDisabled))
			for _, value := range instance.AgentConfig.PluginsConfig {
				fmt.Printf("  %s: %s\n", ptrStr(value.Name), value.DesiredState)
			}
		}
		fmt.Println("----------------------------------------")
		fmt.Printf("\n%s1: 启动   2: 停止   3: 重启   4: 终止   5: 换主公网IP%s\n", cGreen, cReset)
		fmt.Printf("%s6: 升降配 7: 改名   8: Agent插件配置%s\n", cGreen, cReset)
		fmt.Printf("%s9: 管理附加IPv4(多IP)   10: 免SSH远程执行命令%s\n", cGreen, cReset)
		fmt.Printf("%s0: 返回实例列表%s\n", cGreen, cReset)
		fmt.Print("\n请输入需要执行操作的序号: ")
		input := readLine()
		num, _ := strconv.Atoi(input)
		switch num {
		case 1:
			_, err := instanceAction(instance.Id, core.InstanceActionActionStart)
			if err != nil {
				fmt.Printf(cRed + "启动实例失败." + cReset + " %s\n", err.Error())
			} else {
				fmt.Printf(cGreen + "正在启动实例, 请稍后查看实例状态" + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 2:
			_, err := instanceAction(instance.Id, core.InstanceActionActionSoftstop)
			if err != nil {
				fmt.Printf(cRed + "停止实例失败." + cReset + " %s\n", err.Error())
			} else {
				fmt.Printf(cGreen + "正在停止实例, 请稍后查看实例状态" + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 3:
			_, err := instanceAction(instance.Id, core.InstanceActionActionSoftreset)
			if err != nil {
				fmt.Printf(cRed + "重启实例失败." + cReset + " %s\n", err.Error())
			} else {
				fmt.Printf(cGreen + "正在重启实例, 请稍后查看实例状态" + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 4:
			fmt.Printf("确定终止实例？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				err := terminateInstance(instance.Id)
				if err != nil {
					fmt.Printf(cRed + "终止实例失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "正在终止实例, 请稍后查看实例状态" + cReset + "\n")
				}
				time.Sleep(1 * time.Second)
			}

		case 5:
			if len(vnics) == 0 {
				fmt.Printf(cRed + "实例已终止或获取实例VNIC失败，请稍后重试." + cReset + "\n")
				break
			}
			fmt.Printf("将删除当前公共IP并创建一个新的公共IP。确定更换实例公共IP？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				publicIp, err := changePublicIp(vnics)
				if err != nil {
					fmt.Printf(cRed + "更换实例公共IP失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "更换实例公共IP成功, 实例公共IP: " + cReset + "%s\n", *publicIp.IpAddress)
				}
				time.Sleep(1 * time.Second)
			}

		case 6:
			fmt.Printf("升级/降级实例, 请输入CPU个数: ")
			var input string
			var ocpus float32
			var memoryInGBs float32
			input = readLine()
			value, _ := strconv.ParseFloat(input, 32)
			ocpus = float32(value)
			input = ""
			fmt.Printf("升级/降级实例, 请输入内存大小: ")
			input = readLine()
			value, _ = strconv.ParseFloat(input, 32)
			memoryInGBs = float32(value)
			fmt.Println("正在升级/降级实例...")
			_, err := updateInstance(instance.Id, nil, &ocpus, &memoryInGBs, nil, nil)
			if err != nil {
				fmt.Printf(cRed + "升级/降级实例失败." + cReset + " %s\n", err.Error())
			} else {
				fmt.Printf(cGreen + "升级/降级实例成功." + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 7:
			fmt.Printf("请为实例输入一个新的名称: ")
			input := readLine()
			fmt.Println("正在修改实例名称...")
			_, err := updateInstance(instance.Id, &input, nil, nil, nil, nil)
			if err != nil {
				fmt.Printf(cRed + "修改实例名称失败." + cReset + " %s\n", err.Error())
			} else {
				fmt.Printf(cGreen + "修改实例名称成功." + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 8:
			if instance.AgentConfig == nil {
				fmt.Printf("%s当前实例未返回 Agent 插件配置.%s\n", cRed, cReset)
				time.Sleep(1 * time.Second)
				break
			}
			fmt.Printf("Oracle Cloud Agent 插件配置, 请输入 (1: 启用管理和监控插件; 2: 禁用管理和监控插件): ")
			input := readLine()
			if input == "1" {
				disable := false
				_, err := updateInstance(instance.Id, nil, nil, nil, instance.AgentConfig.PluginsConfig, &disable)
				if err != nil {
					fmt.Printf(cRed + "启用管理和监控插件失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "启用管理和监控插件成功." + cReset + "\n")
				}
			} else if input == "2" {
				disable := true
				_, err := updateInstance(instance.Id, nil, nil, nil, instance.AgentConfig.PluginsConfig, &disable)
				if err != nil {
					fmt.Printf(cRed + "禁用管理和监控插件失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "禁用管理和监控插件成功." + cReset + "\n")
				}
			} else {
				fmt.Printf(cRed + "输入错误." + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 9:
			if len(vnics) == 0 {
				fmt.Printf("%s实例已终止或获取实例VNIC失败，请稍后重试.%s\n", cRed, cReset)
				time.Sleep(1 * time.Second)
				break
			}
			manageSecondaryIps(instance, vnics)

		case 10:
			manageRunCommand(instance)

		default:
			listInstances()
			return
		}
	}
}

func listBootVolumes() {
	var bootVolumes []core.BootVolume
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ad := range availabilityDomains {
		wg.Add(1)
		go func(adName *string) {
			defer wg.Done()
			volumes, err := getBootVolumes(adName)
			if err != nil {
				printlnErr("获取引导卷失败", err.Error())
			} else {
				mu.Lock()
				bootVolumes = append(bootVolumes, volumes...)
				mu.Unlock()
			}
		}(ad.Name)
	}
	wg.Wait()

	fmt.Printf("\n" + cGreen + "引导卷" + cReset + " \n(当前账号: %s)\n\n", oracleSection.Name())
	w := new(tabwriter.Writer)
	w.Init(os.Stdout, 4, 8, 1, '\t', 0)
	fmt.Fprintf(w, "%s\t%s\t%s\t%s\t\n", "序号", "名称", "状态　　", "大小(GB)")
	for i, volume := range bootVolumes {
		fmt.Fprintf(w, "%d\t%s\t%s\t%d\t\n", i+1, *volume.DisplayName, getBootVolumeState(volume.LifecycleState), *volume.SizeInGBs)
	}
	w.Flush()
	fmt.Printf("\n")
	var input string
	var index int
	for {
		fmt.Print("请输入序号查看引导卷详细信息: ")
		input = readLine()
		if input == "" {
			showMainMenu()
			return
		}
		index, _ = strconv.Atoi(input)
		if 0 < index && index <= len(bootVolumes) {
			break
		} else {
			input = ""
			index = 0
			fmt.Printf(cRed + "错误! 请输入正确的序号" + cReset + "\n")
		}
	}
	bootvolumeDetails(bootVolumes[index-1].Id)
}

func bootvolumeDetails(bootVolumeId *string) {
	for {
		fmt.Println("正在获取引导卷详细信息...")
		bootVolume, err := getBootVolume(bootVolumeId)
		if err != nil {
			fmt.Printf(cRed + "获取引导卷详细信息失败, 回车返回上一级菜单." + cReset)
			readLine()
			listBootVolumes()
			return
		}

		attachments, err := listBootVolumeAttachments(bootVolume.AvailabilityDomain, bootVolume.CompartmentId, bootVolume.Id)
		attachIns := make([]string, 0)
		if err != nil {
			attachIns = append(attachIns, err.Error())
		} else {
			for _, attachment := range attachments {
				ins, err := getInstance(attachment.InstanceId)
				if err != nil {
					attachIns = append(attachIns, err.Error())
				} else {
					attachIns = append(attachIns, *ins.DisplayName)
				}
			}
		}

		var performance string
		switch *bootVolume.VpusPerGB {
		case 10:
			performance = fmt.Sprintf("均衡 (VPU:%d)", *bootVolume.VpusPerGB)
		case 20:
			performance = fmt.Sprintf("性能较高 (VPU:%d)", *bootVolume.VpusPerGB)
		default:
			performance = fmt.Sprintf("UHP (VPU:%d)", *bootVolume.VpusPerGB)
		}

		fmt.Printf("\n" + cGreen + "引导卷详细信息" + cReset + " \n(当前账号: %s)\n\n", oracleSection.Name())
		fmt.Println("--------------------")
		fmt.Printf("名称: %s\n", *bootVolume.DisplayName)
		fmt.Printf("状态: %s\n", getBootVolumeState(bootVolume.LifecycleState))
		fmt.Printf("可用性域: %s\n", *bootVolume.AvailabilityDomain)
		fmt.Printf("大小(GB): %d\n", *bootVolume.SizeInGBs)
		fmt.Printf("性能: %s\n", performance)
		fmt.Printf("附加的实例: %s\n", strings.Join(attachIns, ","))
		fmt.Println("--------------------")
		fmt.Printf("\n" + cGreen + "1: %s   2: %s   3: %s   4: %s" + cReset + "\n", "修改性能", "修改大小", "分离引导卷", "终止引导卷")
		var input string
		var num int
		fmt.Print("\n请输入需要执行操作的序号: ")
		input = readLine()
		num, _ = strconv.Atoi(input)
		switch num {
		case 1:
			fmt.Printf("修改引导卷性能, 请输入 (1: 均衡; 2: 性能较高): ")
			input := readLine()
			if input == "1" {
				_, err := updateBootVolume(bootVolume.Id, nil, common.Int64(10))
				if err != nil {
					fmt.Printf(cRed + "修改引导卷性能失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "修改引导卷性能成功, 请稍后查看引导卷状态" + cReset + "\n")
				}
			} else if input == "2" {
				_, err := updateBootVolume(bootVolume.Id, nil, common.Int64(20))
				if err != nil {
					fmt.Printf(cRed + "修改引导卷性能失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "修改引导卷性能成功, 请稍后查看引导卷信息" + cReset + "\n")
				}
			} else {
				fmt.Printf(cRed + "输入错误." + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 2:
			fmt.Printf("修改引导卷大小, 请输入 (例如修改为50GB, 输入50): ")
			var input string
			var sizeInGBs int64
			input = readLine()
			sizeInGBs, _ = strconv.ParseInt(input, 10, 64)
			if sizeInGBs > 0 {
				_, err := updateBootVolume(bootVolume.Id, &sizeInGBs, nil)
				if err != nil {
					fmt.Printf(cRed + "修改引导卷大小失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "修改引导卷大小成功, 请稍后查看引导卷信息" + cReset + "\n")
				}
			} else {
				fmt.Printf(cRed + "输入错误." + cReset + "\n")
			}
			time.Sleep(1 * time.Second)

		case 3:
			fmt.Printf("确定分离引导卷？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				for _, attachment := range attachments {
					_, err := detachBootVolume(attachment.Id)
					if err != nil {
						fmt.Printf(cRed + "分离引导卷失败." + cReset + " %s\n", err.Error())
					} else {
						fmt.Printf(cGreen + "分离引导卷成功, 请稍后查看引导卷信息" + cReset + "\n")
					}
				}
			}
			time.Sleep(1 * time.Second)

		case 4:
			fmt.Printf("确定终止引导卷？(输入 y 并回车): ")
			input := readLine()
			if strings.EqualFold(input, "y") {
				_, err := deleteBootVolume(bootVolume.Id)
				if err != nil {
					fmt.Printf(cRed + "终止引导卷失败." + cReset + " %s\n", err.Error())
				} else {
					fmt.Printf(cGreen + "终止引导卷成功, 请稍后查看引导卷信息" + cReset + "\n")
				}

			}
			time.Sleep(1 * time.Second)

		default:
			listBootVolumes()
			return
		}
	}
}

func listLaunchInstanceTemplates() {
	var instanceSections []*ini.Section
	instanceSections = append(instanceSections, instanceBaseSection.ChildSections()...)
	instanceSections = append(instanceSections, oracleSection.ChildSections()...)
	if len(instanceSections) == 0 {
		fmt.Printf(cRed + "未找到实例模版, 回车返回上一级菜单." + cReset)
		readLine()
		showMainMenu()
		return
	}

	for {
		fmt.Printf("\n" + cGreen + "选择对应的实例模版开始创建实例" + cReset + " \n(当前账号: %s)\n\n", oracleSectionName)
		w := new(tabwriter.Writer)
		w.Init(os.Stdout, 4, 8, 1, '\t', 0)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t\n", "序号", "配置", "CPU个数", "内存(GB)")
		for i, instanceSec := range instanceSections {
			cpu := instanceSec.Key("cpus").Value()
			if cpu == "" {
				cpu = "-"
			}
			memory := instanceSec.Key("memoryInGBs").Value()
			if memory == "" {
				memory = "-"
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t\n", i+1, instanceSec.Key("shape").Value(), cpu, memory)
		}
		w.Flush()
		fmt.Printf("\n")
		var input string
		var index int
		for {
			fmt.Print("请输入需要创建的实例的序号: ")
			input = readLine()
			if input == "" {
				showMainMenu()
				return
			}
			index, _ = strconv.Atoi(input)
			if 0 < index && index <= len(instanceSections) {
				break
			} else {
				input = ""
				index = 0
				fmt.Printf(cRed + "错误! 请输入正确的序号" + cReset + "\n")
			}
		}

		instanceSection := instanceSections[index-1]
		instance = Instance{}
		err := instanceSection.MapTo(&instance)
		if err != nil {
			printlnErr("解析实例模版参数失败", err.Error())
			continue
		}

		LaunchInstances(availabilityDomains)
	}

}

func multiBatchLaunchInstances() {
	IPsFilePath := IPsFilePrefix + "-" + time.Now().Format("2006-01-02-150405.txt")
	for _, sec := range oracleSections {
		var err error
		err = initVar(sec)
		if err != nil {
			continue
		}
		// 获取可用性域
		availabilityDomains, err = ListAvailabilityDomains()
		if err != nil {
			printlnErr("获取可用性域失败", err.Error())
			continue
		}
		batchLaunchInstances(sec)
		batchListInstancesIp(IPsFilePath, sec)
		command(cmd)
		sleepRandomSecond(5, 5)
	}
}

func batchLaunchInstances(oracleSec *ini.Section) {
	var instanceSections []*ini.Section
	instanceSections = append(instanceSections, instanceBaseSection.ChildSections()...)
	instanceSections = append(instanceSections, oracleSec.ChildSections()...)
	if len(instanceSections) == 0 {
		return
	}

	printf(cCyan + "[%s] 开始创建" + cReset + "\n", oracleSectionName)
	var SUM, NUM int32 = 0, 0
	sendMessage(fmt.Sprintf("[%s]", oracleSectionName), "开始创建")

	for _, instanceSec := range instanceSections {
		instance = Instance{}
		err := instanceSec.MapTo(&instance)
		if err != nil {
			printlnErr("解析实例模版参数失败", err.Error())
			continue
		}

		sum, num := LaunchInstances(availabilityDomains)

		SUM = SUM + sum
		NUM = NUM + num

	}
	printf(cCyan + "[%s] 结束创建。创建实例总数: %d, 成功 %d , 失败 %d" + cReset + "\n", oracleSectionName, SUM, NUM, SUM-NUM)
	text := fmt.Sprintf("结束创建。创建实例总数: %d, 成功 %d , 失败 %d", SUM, NUM, SUM-NUM)
	sendMessage(fmt.Sprintf("[%s]", oracleSectionName), text)
}

func multiBatchListInstancesIp() {
	IPsFilePath := IPsFilePrefix + "-" + time.Now().Format("2006-01-02-150405.txt")
	_, err := os.Stat(IPsFilePath)
	if err != nil && os.IsNotExist(err) {
		os.Create(IPsFilePath)
	}

	fmt.Printf("正在导出实例公共IP地址...\n")
	for _, sec := range oracleSections {
		err := initVar(sec)
		if err != nil {
			continue
		}
		ListInstancesIPs(IPsFilePath, sec.Name())
	}
	fmt.Printf("导出实例公共IP地址完成，请查看文件 %s\n", IPsFilePath)
}

func batchListInstancesIp(filePath string, sec *ini.Section) {
	_, err := os.Stat(filePath)
	if err != nil && os.IsNotExist(err) {
		os.Create(filePath)
	}
	fmt.Printf("正在导出实例公共IP地址...\n")
	ListInstancesIPs(filePath, sec.Name())
	fmt.Printf("导出实例IP地址完成，请查看文件 %s\n", filePath)
}

func ListInstancesIPs(filePath string, sectionName string) {
	var vnicAttachments []core.VnicAttachment
	var vas []core.VnicAttachment
	var nextPage *string
	var err error
	for {
		vas, nextPage, err = ListVnicAttachments(ctx, computeClient, nil, nextPage)
		if err == nil {
			vnicAttachments = append(vnicAttachments, vas...)
		}
		if nextPage == nil || len(vas) == 0 {
			break
		}
	}

	if err != nil {
		fmt.Printf("ListVnicAttachments Error: %s\n", err.Error())
		return
	}
	file, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Printf("打开文件失败, Error: %s\n", err.Error())
		return
	}
	defer file.Close()
	_, err = io.WriteString(file, "["+sectionName+"]\n")
	if err != nil {
		fmt.Printf("%s\n", err.Error())
	}
	for _, vnicAttachment := range vnicAttachments {
		vnic, err := GetVnic(ctx, networkClient, vnicAttachment.VnicId)
		if err != nil {
			fmt.Printf("IP地址获取失败, %s\n", err.Error())
			continue
		}
		dName := ptrStr(vnic.DisplayName)
		privIp := ptrStr(vnic.PrivateIp)
		pubIp := ptrStr(vnic.PublicIp)
		fmt.Printf("[%s] 实例: %s, 内网IP: %s, 公网IP: %s\n", sectionName, dName, privIp, pubIp)
		_, err = io.WriteString(file, "实例: "+dName+", 内网IP: "+privIp+", 公网IP: "+pubIp+"\n")
		if err != nil {
			fmt.Printf("写入文件失败, Error: %s\n", err.Error())
		}
	}
	_, err = io.WriteString(file, "\n")
	if err != nil {
		fmt.Printf("%s\n", err.Error())
	}
}

// 返回值 sum: 创建实例总数; num: 创建成功的个数
func LaunchInstances(ads []identity.AvailabilityDomain) (sum, num int32) {
	/* 创建实例的几种情况
	 * 1. 设置了 availabilityDomain 参数，即在设置的可用性域中创建 sum 个实例。
	 * 2. 没有设置 availabilityDomain 但是设置了 each 参数。即在获取的每个可用性域中创建 each 个实例，创建的实例总数 sum =  each * adCount。
	 * 3. 没有设置 availabilityDomain 且没有设置 each 参数，即在获取到的可用性域中创建的实例总数为 sum。
	 */

	//可用性域数量
	var adCount int32 = int32(len(ads))
	adName := common.String(instance.AvailabilityDomain)
	each := instance.Each
	sum = instance.Sum

	// 没有设置可用性域并且没有设置each时，才有用。
	var usableAds = make([]identity.AvailabilityDomain, 0)

	//可用性域不固定，即没有提供 availabilityDomain 参数
	var AD_NOT_FIXED bool = false
	var EACH_AD = false
	if adName == nil || *adName == "" {
		AD_NOT_FIXED = true
		if each > 0 {
			EACH_AD = true
			sum = each * adCount
		} else {
			EACH_AD = false
			usableAds = ads
		}
	}

	name := instance.InstanceDisplayName
	if name == "" {
		name = time.Now().Format("instance-20060102-1504")
	}
	displayName := common.String(name)
	if sum > 1 {
		displayName = common.String(name + "-1")
	}
	// create the launch instance request
	request := core.LaunchInstanceRequest{}
	request.CompartmentId = common.String(oracle.Tenancy)
	request.DisplayName = displayName

	// Get a image.
	fmt.Println("正在获取系统镜像...")
	image, err := GetImage(ctx, computeClient)
	if err != nil {
		printlnErr("获取系统镜像失败", err.Error())
		return
	}
	fmt.Println("系统镜像:", *image.DisplayName)

	var shape core.Shape
	if strings.Contains(strings.ToLower(instance.Shape), "flex") && instance.Ocpus > 0 && instance.MemoryInGBs > 0 {
		shape.Shape = &instance.Shape
		shape.Ocpus = &instance.Ocpus
		shape.MemoryInGBs = &instance.MemoryInGBs
	} else {
		fmt.Println("正在获取Shape信息...")
		shape, err = getShape(image.Id, instance.Shape)
		if err != nil {
			printlnErr("获取Shape信息失败", err.Error())
			return
		}
	}

	request.Shape = shape.Shape
	if strings.Contains(strings.ToLower(*shape.Shape), "flex") {
		request.ShapeConfig = &core.LaunchInstanceShapeConfigDetails{
			Ocpus:       shape.Ocpus,
			MemoryInGBs: shape.MemoryInGBs,
		}
		if instance.Burstable == "1/8" {
			request.ShapeConfig.BaselineOcpuUtilization = core.LaunchInstanceShapeConfigDetailsBaselineOcpuUtilization8
		} else if instance.Burstable == "1/2" {
			request.ShapeConfig.BaselineOcpuUtilization = core.LaunchInstanceShapeConfigDetailsBaselineOcpuUtilization2
		}
	}

	// create a subnet or get the one already created
	fmt.Println("正在获取子网...")
	subnet, err := CreateOrGetNetworkInfrastructure(ctx, networkClient)
	if err != nil {
		printlnErr("获取子网失败", err.Error())
		return
	}
	fmt.Println("子网:", *subnet.DisplayName)
	request.CreateVnicDetails = &core.CreateVnicDetails{SubnetId: subnet.Id}

	sd := core.InstanceSourceViaImageDetails{}
	sd.ImageId = image.Id
	if instance.BootVolumeSizeInGBs > 0 {
		sd.BootVolumeSizeInGBs = common.Int64(instance.BootVolumeSizeInGBs)
	}
	request.SourceDetails = sd
	request.IsPvEncryptionInTransitEnabled = common.Bool(true)

	metaData := map[string]string{}
	metaData["ssh_authorized_keys"] = instance.SSH_Public_Key
	if instance.CloudInit != "" {
		metaData["user_data"] = instance.CloudInit
	}
	request.Metadata = metaData

	minTime := instance.MinTime
	maxTime := instance.MaxTime

	SKIP_RETRY_MAP := make(map[int32]bool)
	var usableAdsTemp = make([]identity.AvailabilityDomain, 0)

	retry := instance.Retry // 重试次数
	var failTimes int32 = 0 // 失败次数

	// 记录尝试创建实例的次数
	var runTimes int32 = 0

	var adIndex int32 = 0 // 当前可用性域下标
	var pos int32 = 0     // for 循环次数
	var SUCCESS = false   // 创建是否成功

	var startTime = time.Now()

	var bootVolumeSize float64
	if instance.BootVolumeSizeInGBs > 0 {
		bootVolumeSize = float64(instance.BootVolumeSizeInGBs)
	} else {
		bootVolumeSize = math.Round(float64(*image.SizeInMBs) / float64(1024))
	}
	printf(cCyan + "[%s] 开始创建 %s 实例, OCPU: %g 内存: %g 引导卷: %g " + cReset + "\n", oracleSectionName, *shape.Shape, *shape.Ocpus, *shape.MemoryInGBs, bootVolumeSize)
	if EACH {
		text := fmt.Sprintf("正在尝试创建第 %d 个实例...⏳\n区域: %s\n实例配置: %s\nOCPU计数: %g\n内存(GB): %g\n引导卷(GB): %g\n创建个数: %d", pos+1, oracle.Region, *shape.Shape, *shape.Ocpus, *shape.MemoryInGBs, bootVolumeSize, sum)
		_, err := sendMessage("", text)
		if err != nil {
			printlnErr("Telegram 消息提醒发送失败", err.Error())
		}
	}

	for pos < sum {

		if AD_NOT_FIXED {
			if EACH_AD {
				if pos%each == 0 && failTimes == 0 {
					adName = ads[adIndex].Name
					adIndex++
				}
			} else {
				if SUCCESS {
					adIndex = 0
				}
				if adIndex >= adCount {
					adIndex = 0
				}
				//adName = ads[adIndex].Name
				adName = usableAds[adIndex].Name
				adIndex++
			}
		}

		runTimes++
		printf(cCyan + "[%s] 正在尝试创建第 %d 个实例, AD: %s" + cReset + "\n", oracleSectionName, pos+1, *adName)
		printf(cCyan + "[%s] 当前尝试次数: %d " + cReset + "\n", oracleSectionName, runTimes)
		request.AvailabilityDomain = adName
		createResp, err := computeClient.LaunchInstance(ctx, request)

		if err == nil {
			// 创建实例成功
			SUCCESS = true
			num++ //成功个数+1

			duration := fmtDuration(time.Since(startTime))

			printf(cGreen + "[%s] 第 %d 个实例抢到了🎉, 正在启动中请稍等...⌛️ " + cReset + "\n", oracleSectionName, pos+1)
			var msg Message
			var msgErr error
			var text string
			if EACH {
				text = fmt.Sprintf("第 %d 个实例抢到了🎉, 正在启动中请稍等...⌛️\n区域: %s\n实例名称: %s\n公共IP: 获取中...⏳\n可用性域:%s\n实例配置: %s\nOCPU计数: %g\n内存(GB): %g\n引导卷(GB): %g\n创建个数: %d\n尝试次数: %d\n耗时: %s", pos+1, oracle.Region, *createResp.Instance.DisplayName, *createResp.Instance.AvailabilityDomain, *shape.Shape, *shape.Ocpus, *shape.MemoryInGBs, bootVolumeSize, sum, runTimes, duration)
				msg, msgErr = sendMessage("", text)
			}
			// 获取实例公共IP
			var strIps string
			ips, err := getInstancePublicIps(createResp.Instance.Id)
			if err != nil {
				printf(cGreen + "[%s] 第 %d 个实例抢到了🎉, 但是启动失败❌ 错误信息: " + cReset + "%s\n", oracleSectionName, pos+1, err.Error())
				text = fmt.Sprintf("第 %d 个实例抢到了🎉, 但是启动失败❌实例已被终止😔\n区域: %s\n实例名称: %s\n可用性域:%s\n实例配置: %s\nOCPU计数: %g\n内存(GB): %g\n引导卷(GB): %g\n创建个数: %d\n尝试次数: %d\n耗时: %s", pos+1, oracle.Region, *createResp.Instance.DisplayName, *createResp.Instance.AvailabilityDomain, *shape.Shape, *shape.Ocpus, *shape.MemoryInGBs, bootVolumeSize, sum, runTimes, duration)
			} else {
				strIps = strings.Join(ips, ",")
				printf(cGreen + "[%s] 第 %d 个实例抢到了🎉, 启动成功✅. 实例名称: %s, 公共IP: %s" + cReset + "\n", oracleSectionName, pos+1, *createResp.Instance.DisplayName, strIps)
				text = fmt.Sprintf("第 %d 个实例抢到了🎉, 启动成功✅\n区域: %s\n实例名称: %s\n公共IP: %s\n可用性域:%s\n实例配置: %s\nOCPU计数: %g\n内存(GB): %g\n引导卷(GB): %g\n创建个数: %d\n尝试次数: %d\n耗时: %s", pos+1, oracle.Region, *createResp.Instance.DisplayName, strIps, *createResp.Instance.AvailabilityDomain, *shape.Shape, *shape.Ocpus, *shape.MemoryInGBs, bootVolumeSize, sum, runTimes, duration)
			}
			if EACH {
				if msgErr != nil {
					sendMessage("", text)
				} else {
					editMessage(msg.MessageId, "", text)
				}
			}

			sleepRandomSecond(minTime, maxTime)

			displayName = common.String(fmt.Sprintf("%s-%d", name, pos+1))
			request.DisplayName = displayName

		} else {
			// 创建实例失败
			SUCCESS = false
			// 错误信息
			errInfo := err.Error()
			// 是否跳过重试
			SKIP_RETRY := false

			//isRetryable := common.IsErrorRetryableByDefault(err)
			//isNetErr := common.IsNetworkError(err)
			servErr, isServErr := common.IsServiceError(err)

			// API Errors: https://docs.cloud.oracle.com/Content/API/References/apierrors.htm

			if isServErr && ((400 <= servErr.GetHTTPStatusCode() && servErr.GetHTTPStatusCode() <= 405) ||
				(servErr.GetHTTPStatusCode() == 409 && !strings.EqualFold(servErr.GetCode(), "IncorrectState")) ||
				servErr.GetHTTPStatusCode() == 412 || servErr.GetHTTPStatusCode() == 413 || servErr.GetHTTPStatusCode() == 422 ||
				servErr.GetHTTPStatusCode() == 431 || servErr.GetHTTPStatusCode() == 501) {
				// 不可重试
				if isServErr {
					errInfo = servErr.GetMessage()
				}
				duration := fmtDuration(time.Since(startTime))
				printf(cRed + "[%s] 第 %d 个实例创建失败了❌, 错误信息: " + cReset + "%s\n", oracleSectionName, pos+1, errInfo)
				if EACH {
					text := fmt.Sprintf("第 %d 个实例创建失败了❌\n错误信息: %s\n区域: %s\n可用性域: %s\n实例配置: %s\nOCPU计数: %g\n内存(GB): %g\n引导卷(GB): %g\n创建个数: %d\n尝试次数: %d\n耗时:%s", pos+1, errInfo, oracle.Region, *adName, *shape.Shape, *shape.Ocpus, *shape.MemoryInGBs, bootVolumeSize, sum, runTimes, duration)
					sendMessage("", text)
				}

				SKIP_RETRY = true
				if AD_NOT_FIXED && !EACH_AD {
					SKIP_RETRY_MAP[adIndex-1] = true
				}

			} else {
				// 可重试
				if isServErr {
					errInfo = servErr.GetMessage()
				}
				printf(cRed + "[%s] 创建失败, Error: " + cReset + "%s\n", oracleSectionName, errInfo)

				SKIP_RETRY = false
				if AD_NOT_FIXED && !EACH_AD {
					SKIP_RETRY_MAP[adIndex-1] = false
				}
			}

			sleepRandomSecond(minTime, maxTime)

			if AD_NOT_FIXED {
				if !EACH_AD {
					if adIndex < adCount {
						// 没有设置可用性域，且没有设置each。即在获取到的每个可用性域里尝试创建。当前使用的可用性域不是最后一个，继续尝试。
						continue
					} else {
						// 当前使用的可用性域是最后一个，判断失败次数是否达到重试次数，未达到重试次数继续尝试。
						failTimes++

						for index, skip := range SKIP_RETRY_MAP {
							if !skip {
								usableAdsTemp = append(usableAdsTemp, usableAds[index])
							}
						}

						// 重新设置 usableAds
						usableAds = usableAdsTemp
						adCount = int32(len(usableAds))

						// 重置变量
						usableAdsTemp = nil
						for k := range SKIP_RETRY_MAP {
							delete(SKIP_RETRY_MAP, k)
						}

						// 判断是否需要重试
						if (retry < 0 || failTimes <= retry) && adCount > 0 {
							continue
						}
					}

					adIndex = 0

				} else {
					// 没有设置可用性域，且设置了each，即在每个域创建each个实例。判断失败次数继续尝试。
					failTimes++
					if (retry < 0 || failTimes <= retry) && !SKIP_RETRY {
						continue
					}
				}

			} else {
				//设置了可用性域，判断是否需要重试
				failTimes++
				if (retry < 0 || failTimes <= retry) && !SKIP_RETRY {
					continue
				}
			}

		}

		// 重置变量
		usableAds = ads
		adCount = int32(len(usableAds))
		usableAdsTemp = nil
		for k := range SKIP_RETRY_MAP {
			delete(SKIP_RETRY_MAP, k)
		}

		// 成功或者失败次数达到重试次数，重置失败次数为0
		failTimes = 0

		// 重置尝试创建实例次数
		runTimes = 0
		startTime = time.Now()

		// for 循环次数+1
		pos++

		if pos < sum && EACH {
			text := fmt.Sprintf("正在尝试创建第 %d 个实例...⏳\n区域: %s\n实例配置: %s\nOCPU计数: %g\n内存(GB): %g\n引导卷(GB): %g\n创建个数: %d", pos+1, oracle.Region, *shape.Shape, *shape.Ocpus, *shape.MemoryInGBs, bootVolumeSize, sum)
			sendMessage("", text)
		}
	}
	return
}

func sleepRandomSecond(min, max int32) {
	var second int32
	if min <= 0 || max <= 0 {
		second = 1
	} else if min >= max {
		second = max
	} else {
		second = rand.Int31n(max-min) + min
	}
	printf("Sleep %d Second...\n", second)
	time.Sleep(time.Duration(second) * time.Second)
}

// ExampleLaunchInstance does create an instance
// NOTE: launch instance will create a new instance and VCN. please make sure delete the instance
// after execute this sample code, otherwise, you will be charged for the running instance
func ExampleLaunchInstance() {
	c, err := core.NewComputeClientWithConfigurationProvider(provider)
	helpers.FatalIfError(err)
	networkClient, err := core.NewVirtualNetworkClientWithConfigurationProvider(provider)
	helpers.FatalIfError(err)
	ctx := context.Background()

	// create the launch instance request
	request := core.LaunchInstanceRequest{}
	request.CompartmentId = common.String(oracle.Tenancy)
	request.DisplayName = common.String(instance.InstanceDisplayName)
	request.AvailabilityDomain = common.String(instance.AvailabilityDomain)

	// create a subnet or get the one already created
	subnet, err := CreateOrGetNetworkInfrastructure(ctx, networkClient)
	helpers.FatalIfError(err)
	fmt.Println("subnet created")
	request.CreateVnicDetails = &core.CreateVnicDetails{SubnetId: subnet.Id}

	// get a image
	images, err := listImages(ctx, c)
	helpers.FatalIfError(err)
	image := images[0]
	fmt.Println("list images")
	request.SourceDetails = core.InstanceSourceViaImageDetails{
		ImageId:             image.Id,
		BootVolumeSizeInGBs: common.Int64(instance.BootVolumeSizeInGBs),
	}

	// use [config.Shape] to create instance
	request.Shape = common.String(instance.Shape)

	request.ShapeConfig = &core.LaunchInstanceShapeConfigDetails{
		Ocpus:       common.Float32(instance.Ocpus),
		MemoryInGBs: common.Float32(instance.MemoryInGBs),
	}

	// add ssh_authorized_keys
	//metaData := map[string]string{
	//	"ssh_authorized_keys": config.SSH_Public_Key,
	//}
	//request.Metadata = metaData
	request.Metadata = map[string]string{"ssh_authorized_keys": instance.SSH_Public_Key}

	// default retry policy will retry on non-200 response
	request.RequestMetadata = helpers.GetRequestMetadataWithDefaultRetryPolicy()

	createResp, err := c.LaunchInstance(ctx, request)
	helpers.FatalIfError(err)

	fmt.Println("launching instance")

	// should retry condition check which returns a bool value indicating whether to do retry or not
	// it checks the lifecycle status equals to Running or not for this case
	shouldRetryFunc := func(r common.OCIOperationResponse) bool {
		if converted, ok := r.Response.(core.GetInstanceResponse); ok {
			return converted.LifecycleState != core.InstanceLifecycleStateRunning
		}
		return true
	}

	// create get instance request with a retry policy which takes a function
	// to determine shouldRetry or not
	pollingGetRequest := core.GetInstanceRequest{
		InstanceId:      createResp.Instance.Id,
		RequestMetadata: helpers.GetRequestMetadataWithCustomizedRetryPolicy(shouldRetryFunc),
	}

	instance, pollError := c.GetInstance(ctx, pollingGetRequest)
	helpers.FatalIfError(pollError)

	fmt.Println("instance launched")

	// 创建辅助 VNIC 并将其附加到指定的实例
	attachVnicResponse, err := c.AttachVnic(context.Background(), core.AttachVnicRequest{
		AttachVnicDetails: core.AttachVnicDetails{
			CreateVnicDetails: &core.CreateVnicDetails{
				SubnetId:       subnet.Id,
				AssignPublicIp: common.Bool(true),
			},
			InstanceId: instance.Id,
		},
	})

	helpers.FatalIfError(err)
	fmt.Println("vnic attached")

	vnicState := attachVnicResponse.VnicAttachment.LifecycleState
	for vnicState != core.VnicAttachmentLifecycleStateAttached {
		time.Sleep(15 * time.Second)
		getVnicAttachmentRequest, err := c.GetVnicAttachment(context.Background(), core.GetVnicAttachmentRequest{
			VnicAttachmentId: attachVnicResponse.Id,
		})
		helpers.FatalIfError(err)
		vnicState = getVnicAttachmentRequest.VnicAttachment.LifecycleState
	}

	// 分离并删除指定的辅助 VNIC
	_, err = c.DetachVnic(context.Background(), core.DetachVnicRequest{
		VnicAttachmentId: attachVnicResponse.Id,
	})

	helpers.FatalIfError(err)
	fmt.Println("vnic dettached")

	defer func() {
		terminateInstance(createResp.Id)

		client, clerr := core.NewVirtualNetworkClientWithConfigurationProvider(common.DefaultConfigProvider())
		helpers.FatalIfError(clerr)

		vcnID := subnet.VcnId
		deleteSubnet(ctx, client, subnet.Id)
		deleteVcn(ctx, client, vcnID)
	}()

	// Output:
	// subnet created
	// list images
	// list shapes
	// launching instance
	// instance launched
	// vnic attached
	// vnic dettached
	// terminating instance
	// instance terminated
	// deleteing subnet
	// subnet deleted
	// deleteing VCN
	// VCN deleted
}

func getProvider(oracle Oracle) (common.ConfigurationProvider, error) {
	content, err := ioutil.ReadFile(oracle.Key_file)
	if err != nil {
		return nil, err
	}
	privateKey := string(content)
	privateKeyPassphrase := common.String(oracle.Key_password)
	return common.NewRawConfigurationProvider(oracle.Tenancy, oracle.User, oracle.Region, oracle.Fingerprint, privateKey, privateKeyPassphrase), nil
}

// 创建或获取基础网络设施
func CreateOrGetNetworkInfrastructure(ctx context.Context, c core.VirtualNetworkClient) (subnet core.Subnet, err error) {
	var vcn core.Vcn
	vcn, err = createOrGetVcn(ctx, c)
	if err != nil {
		return
	}
	var gateway core.InternetGateway
	gateway, err = createOrGetInternetGateway(c, vcn.Id)
	if err != nil {
		return
	}
	_, err = createOrGetRouteTable(c, gateway.Id, vcn.Id)
	if err != nil {
		return
	}
	subnet, err = createOrGetSubnetWithDetails(
		ctx, c, vcn.Id,
		common.String(instance.SubnetDisplayName),
		common.String("10.0.0.0/20"),
		common.String("subnetdns"),
		common.String(instance.AvailabilityDomain))
	return
}

// CreateOrGetSubnetWithDetails either creates a new Virtual Cloud Network (VCN) or get the one already exist
// with detail info
func createOrGetSubnetWithDetails(ctx context.Context, c core.VirtualNetworkClient, vcnID *string,
	displayName *string, cidrBlock *string, dnsLabel *string, availableDomain *string) (subnet core.Subnet, err error) {
	var subnets []core.Subnet
	subnets, err = listSubnets(ctx, c, vcnID)
	if err != nil {
		return
	}

	if displayName == nil {
		displayName = common.String(instance.SubnetDisplayName)
	}

	if len(subnets) > 0 && *displayName == "" {
		subnet = subnets[0]
		return
	}

	// check if the subnet has already been created
	for _, element := range subnets {
		if *element.DisplayName == *displayName {
			// find the subnet, return it
			subnet = element
			return
		}
	}

	// create a new subnet
	fmt.Printf("开始创建Subnet（没有可用的Subnet，或指定的Subnet不存在）\n")
	// 子网名称为空，以当前时间为名称创建子网
	if *displayName == "" {
		displayName = common.String(time.Now().Format("subnet-20060102-1504"))
	}
	request := core.CreateSubnetRequest{}
	//request.AvailabilityDomain = availableDomain //省略此属性创建区域性子网(regional subnet)，提供此属性创建特定于可用性域的子网。建议创建区域性子网。
	request.CompartmentId = &oracle.Tenancy
	request.CidrBlock = cidrBlock
	request.DisplayName = displayName
	request.DnsLabel = dnsLabel
	request.RequestMetadata = getCustomRequestMetadataWithRetryPolicy()

	request.VcnId = vcnID
	var r core.CreateSubnetResponse
	r, err = c.CreateSubnet(ctx, request)
	if err != nil {
		return
	}
	// retry condition check, stop unitl return true
	pollUntilAvailable := func(r common.OCIOperationResponse) bool {
		if converted, ok := r.Response.(core.GetSubnetResponse); ok {
			return converted.LifecycleState != core.SubnetLifecycleStateAvailable
		}
		return true
	}

	pollGetRequest := core.GetSubnetRequest{
		SubnetId:        r.Id,
		RequestMetadata: helpers.GetRequestMetadataWithCustomizedRetryPolicy(pollUntilAvailable),
	}

	// wait for lifecyle become running
	_, err = c.GetSubnet(ctx, pollGetRequest)
	if err != nil {
		return
	}

	// update the security rules
	getReq := core.GetSecurityListRequest{
		SecurityListId:  common.String(r.SecurityListIds[0]),
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}

	var getResp core.GetSecurityListResponse
	getResp, err = c.GetSecurityList(ctx, getReq)
	if err != nil {
		return
	}

	// this security rule allows remote control the instance
	/*portRange := core.PortRange{
		Max: common.Int(1521),
		Min: common.Int(1521),
	}*/

	newRules := append(getResp.IngressSecurityRules, core.IngressSecurityRule{
		//Protocol: common.String("6"), // TCP
		Protocol: common.String("all"), // 允许所有协议
		Source:   common.String("0.0.0.0/0"),
		/*TcpOptions: &core.TcpOptions{
			DestinationPortRange: &portRange, // 省略该参数，允许所有目标端口。
		},*/
	})

	updateReq := core.UpdateSecurityListRequest{
		SecurityListId:  common.String(r.SecurityListIds[0]),
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}

	updateReq.IngressSecurityRules = newRules

	_, err = c.UpdateSecurityList(ctx, updateReq)
	if err != nil {
		return
	}
	fmt.Printf("Subnet创建成功: %s\n", *r.Subnet.DisplayName)
	subnet = r.Subnet
	return
}

// 列出指定虚拟云网络 (VCN) 中的所有子网
func listSubnets(ctx context.Context, c core.VirtualNetworkClient, vcnID *string) (subnets []core.Subnet, err error) {
	request := core.ListSubnetsRequest{
		CompartmentId:   &oracle.Tenancy,
		VcnId:           vcnID,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	var r core.ListSubnetsResponse
	r, err = c.ListSubnets(ctx, request)
	if err != nil {
		return
	}
	subnets = r.Items
	return
}

// 创建一个新的虚拟云网络 (VCN) 或获取已经存在的虚拟云网络
func createOrGetVcn(ctx context.Context, c core.VirtualNetworkClient) (core.Vcn, error) {
	var vcn core.Vcn
	vcnItems, err := listVcns(ctx, c)
	if err != nil {
		return vcn, err
	}
	displayName := common.String(instance.VcnDisplayName)
	if len(vcnItems) > 0 && *displayName == "" {
		vcn = vcnItems[0]
		return vcn, err
	}
	for _, element := range vcnItems {
		if *element.DisplayName == instance.VcnDisplayName {
			// VCN already created, return it
			vcn = element
			return vcn, err
		}
	}
	// create a new VCN
	fmt.Println("开始创建VCN（没有可用的VCN，或指定的VCN不存在）")
	if *displayName == "" {
		displayName = common.String(time.Now().Format("vcn-20060102-1504"))
	}
	request := core.CreateVcnRequest{}
	request.RequestMetadata = getCustomRequestMetadataWithRetryPolicy()
	request.CidrBlock = common.String("10.0.0.0/16")
	request.CompartmentId = common.String(oracle.Tenancy)
	request.DisplayName = displayName
	request.DnsLabel = common.String("vcndns")
	r, err := c.CreateVcn(ctx, request)
	if err != nil {
		return vcn, err
	}
	fmt.Printf("VCN创建成功: %s\n", *r.Vcn.DisplayName)
	vcn = r.Vcn
	return vcn, err
}

// 列出所有虚拟云网络 (VCN)
func listVcns(ctx context.Context, c core.VirtualNetworkClient) ([]core.Vcn, error) {
	request := core.ListVcnsRequest{
		CompartmentId:   &oracle.Tenancy,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	r, err := c.ListVcns(ctx, request)
	if err != nil {
		return nil, err
	}
	return r.Items, err
}

// 创建或者获取 Internet 网关
func createOrGetInternetGateway(c core.VirtualNetworkClient, vcnID *string) (core.InternetGateway, error) {
	//List Gateways
	var gateway core.InternetGateway
	listGWRequest := core.ListInternetGatewaysRequest{
		CompartmentId:   &oracle.Tenancy,
		VcnId:           vcnID,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}

	listGWRespone, err := c.ListInternetGateways(ctx, listGWRequest)
	if err != nil {
		fmt.Printf("Internet gateway list error: %s\n", err.Error())
		return gateway, err
	}

	if len(listGWRespone.Items) >= 1 {
		//Gateway with name already exists
		gateway = listGWRespone.Items[0]
	} else {
		//Create new Gateway
		fmt.Printf("开始创建Internet网关\n")
		enabled := true
		createGWDetails := core.CreateInternetGatewayDetails{
			CompartmentId: &oracle.Tenancy,
			IsEnabled:     &enabled,
			VcnId:         vcnID,
		}

		createGWRequest := core.CreateInternetGatewayRequest{
			CreateInternetGatewayDetails: createGWDetails,
			RequestMetadata:              getCustomRequestMetadataWithRetryPolicy()}

		createGWResponse, err := c.CreateInternetGateway(ctx, createGWRequest)

		if err != nil {
			fmt.Printf("Internet gateway create error: %s\n", err.Error())
			return gateway, err
		}
		gateway = createGWResponse.InternetGateway
		fmt.Printf("Internet网关创建成功: %s\n", *gateway.DisplayName)
	}
	return gateway, err
}

// 创建或者获取路由表
func createOrGetRouteTable(c core.VirtualNetworkClient, gatewayID, VcnID *string) (routeTable core.RouteTable, err error) {
	//List Route Table
	listRTRequest := core.ListRouteTablesRequest{
		CompartmentId:   &oracle.Tenancy,
		VcnId:           VcnID,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	var listRTResponse core.ListRouteTablesResponse
	listRTResponse, err = c.ListRouteTables(ctx, listRTRequest)
	if err != nil {
		fmt.Printf("Route table list error: %s\n", err.Error())
		return
	}

	cidrRange := "0.0.0.0/0"
	rr := core.RouteRule{
		NetworkEntityId: gatewayID,
		Destination:     &cidrRange,
		DestinationType: core.RouteRuleDestinationTypeCidrBlock,
	}

	if len(listRTResponse.Items) >= 1 {
		//Default Route Table found and has at least 1 route rule
		if len(listRTResponse.Items[0].RouteRules) >= 1 {
			routeTable = listRTResponse.Items[0]
			//Default Route table needs route rule adding
		} else {
			fmt.Printf("路由表未添加规则，开始添加Internet路由规则\n")
			updateRTDetails := core.UpdateRouteTableDetails{
				RouteRules: []core.RouteRule{rr},
			}

			updateRTRequest := core.UpdateRouteTableRequest{
				RtId:                    listRTResponse.Items[0].Id,
				UpdateRouteTableDetails: updateRTDetails,
				RequestMetadata:         getCustomRequestMetadataWithRetryPolicy(),
			}
			var updateRTResponse core.UpdateRouteTableResponse
			updateRTResponse, err = c.UpdateRouteTable(ctx, updateRTRequest)
			if err != nil {
				fmt.Printf("Error updating route table: %s\n", err)
				return
			}
			fmt.Printf("Internet路由规则添加成功\n")
			routeTable = updateRTResponse.RouteTable
		}

	} else {
		//No default route table found
		fmt.Printf("Error could not find VCN default route table, VCN OCID: %s Could not find route table.\n", *VcnID)
	}
	return
}

// 获取符合条件系统镜像中的第一个
func GetImage(ctx context.Context, c core.ComputeClient) (image core.Image, err error) {
	var images []core.Image
	images, err = listImages(ctx, c)
	if err != nil {
		return
	}
	if len(images) > 0 {
		image = images[0]
	} else {
		err = fmt.Errorf("未找到[%s %s]的镜像, 或该镜像不支持[%s]", instance.OperatingSystem, instance.OperatingSystemVersion, instance.Shape)
	}
	return
}

// 列出所有符合条件的系统镜像
func listImages(ctx context.Context, c core.ComputeClient) ([]core.Image, error) {
	if instance.OperatingSystem == "" || instance.OperatingSystemVersion == "" {
		return nil, errors.New("操作系统类型和版本不能为空, 请检查配置文件")
	}
	request := core.ListImagesRequest{
		CompartmentId:          common.String(oracle.Tenancy),
		OperatingSystem:        common.String(instance.OperatingSystem),
		OperatingSystemVersion: common.String(instance.OperatingSystemVersion),
		Shape:                  common.String(instance.Shape),
		RequestMetadata:        getCustomRequestMetadataWithRetryPolicy(),
	}
	r, err := c.ListImages(ctx, request)
	return r.Items, err
}

func getShape(imageId *string, shapeName string) (core.Shape, error) {
	var shape core.Shape
	shapes, err := listShapes(ctx, computeClient, imageId)
	if err != nil {
		return shape, err
	}
	for _, s := range shapes {
		if strings.EqualFold(*s.Shape, shapeName) {
			shape = s
			return shape, nil
		}
	}
	err = errors.New("没有符合条件的Shape")
	return shape, err
}

// ListShapes Lists the shapes that can be used to launch an instance within the specified compartment.
func listShapes(ctx context.Context, c core.ComputeClient, imageID *string) ([]core.Shape, error) {
	request := core.ListShapesRequest{
		CompartmentId:   common.String(oracle.Tenancy),
		ImageId:         imageID,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	r, err := c.ListShapes(ctx, request)
	if err == nil && (r.Items == nil || len(r.Items) == 0) {
		err = errors.New("没有符合条件的Shape")
	}
	return r.Items, err
}

// 列出符合条件的可用性域
func ListAvailabilityDomains() ([]identity.AvailabilityDomain, error) {
	req := identity.ListAvailabilityDomainsRequest{
		CompartmentId:   common.String(oracle.Tenancy),
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := identityClient.ListAvailabilityDomains(ctx, req)
	return resp.Items, err
}

func getUsers() {
	req := identity.ListUsersRequest{
		CompartmentId:   &oracle.Tenancy,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, _ := identityClient.ListUsers(ctx, req)
	for _, user := range resp.Items {
		var userName string
		if user.Name != nil {
			userName = *user.Name
		}
		var email string
		if user.Email != nil {
			email = *user.Email
		}
		fmt.Println("用户名:", userName, "邮箱:", email)
	}

}

func ListInstances(ctx context.Context, c core.ComputeClient, page *string) ([]core.Instance, *string, error) {
	req := core.ListInstancesRequest{
		CompartmentId:   common.String(oracle.Tenancy),
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
		Limit:           common.Int(100),
		Page:            page,
	}
	resp, err := c.ListInstances(ctx, req)
	return resp.Items, resp.OpcNextPage, err
}

func ListVnicAttachments(ctx context.Context, c core.ComputeClient, instanceId *string, page *string) ([]core.VnicAttachment, *string, error) {
	req := core.ListVnicAttachmentsRequest{
		CompartmentId:   common.String(oracle.Tenancy),
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
		Limit:           common.Int(100),
		Page:            page,
	}
	if instanceId != nil && *instanceId != "" {
		req.InstanceId = instanceId
	}
	resp, err := c.ListVnicAttachments(ctx, req)
	return resp.Items, resp.OpcNextPage, err
}

func GetVnic(ctx context.Context, c core.VirtualNetworkClient, vnicID *string) (core.Vnic, error) {
	req := core.GetVnicRequest{
		VnicId:          vnicID,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := c.GetVnic(ctx, req)
	if err != nil && resp.RawResponse != nil {
		err = errors.New(resp.RawResponse.Status)
	}
	return resp.Vnic, err
}

// 终止实例
// https://docs.oracle.com/en-us/iaas/api/#/en/iaas/20160918/Instance/TerminateInstance
func terminateInstance(id *string) error {
	request := core.TerminateInstanceRequest{
		InstanceId:         id,
		PreserveBootVolume: common.Bool(false),
		RequestMetadata:    getCustomRequestMetadataWithRetryPolicy(),
	}
	_, err := computeClient.TerminateInstance(ctx, request)
	return err

	//fmt.Println("terminating instance")

	/*
		// should retry condition check which returns a bool value indicating whether to do retry or not
		// it checks the lifecycle status equals to Terminated or not for this case
		shouldRetryFunc := func(r common.OCIOperationResponse) bool {
			if converted, ok := r.Response.(core.GetInstanceResponse); ok {
				return converted.LifecycleState != core.InstanceLifecycleStateTerminated
			}
			return true
		}

		pollGetRequest := core.GetInstanceRequest{
			InstanceId:      id,
			RequestMetadata: helpers.GetRequestMetadataWithCustomizedRetryPolicy(shouldRetryFunc),
		}

		_, pollErr := c.GetInstance(ctx, pollGetRequest)
		helpers.FatalIfError(pollErr)
		fmt.Println("instance terminated")
	*/
}

// 删除虚拟云网络
func deleteVcn(ctx context.Context, c core.VirtualNetworkClient, id *string) {
	request := core.DeleteVcnRequest{
		VcnId:           id,
		RequestMetadata: helpers.GetRequestMetadataWithDefaultRetryPolicy(),
	}

	fmt.Println("deleteing VCN")
	_, err := c.DeleteVcn(ctx, request)
	helpers.FatalIfError(err)

	// should retry condition check which returns a bool value indicating whether to do retry or not
	// it checks the lifecycle status equals to Terminated or not for this case
	shouldRetryFunc := func(r common.OCIOperationResponse) bool {
		if serviceError, ok := common.IsServiceError(r.Error); ok && serviceError.GetHTTPStatusCode() == 404 {
			// resource been deleted, stop retry
			return false
		}

		if converted, ok := r.Response.(core.GetVcnResponse); ok {
			return converted.LifecycleState != core.VcnLifecycleStateTerminated
		}
		return true
	}

	pollGetRequest := core.GetVcnRequest{
		VcnId:           id,
		RequestMetadata: helpers.GetRequestMetadataWithCustomizedRetryPolicy(shouldRetryFunc),
	}

	_, pollErr := c.GetVcn(ctx, pollGetRequest)
	if serviceError, ok := common.IsServiceError(pollErr); !ok ||
		(ok && serviceError.GetHTTPStatusCode() != 404) {
		// fail if the error is not service error or
		// if the error is service error and status code not equals to 404
		helpers.FatalIfError(pollErr)
	}
	fmt.Println("VCN deleted")
}

// 删除子网
func deleteSubnet(ctx context.Context, c core.VirtualNetworkClient, id *string) {
	request := core.DeleteSubnetRequest{
		SubnetId:        id,
		RequestMetadata: helpers.GetRequestMetadataWithDefaultRetryPolicy(),
	}

	_, err := c.DeleteSubnet(context.Background(), request)
	helpers.FatalIfError(err)

	fmt.Println("deleteing subnet")

	// should retry condition check which returns a bool value indicating whether to do retry or not
	// it checks the lifecycle status equals to Terminated or not for this case
	shouldRetryFunc := func(r common.OCIOperationResponse) bool {
		if serviceError, ok := common.IsServiceError(r.Error); ok && serviceError.GetHTTPStatusCode() == 404 {
			// resource been deleted
			return false
		}

		if converted, ok := r.Response.(core.GetSubnetResponse); ok {
			return converted.LifecycleState != core.SubnetLifecycleStateTerminated
		}
		return true
	}

	pollGetRequest := core.GetSubnetRequest{
		SubnetId:        id,
		RequestMetadata: helpers.GetRequestMetadataWithCustomizedRetryPolicy(shouldRetryFunc),
	}

	_, pollErr := c.GetSubnet(ctx, pollGetRequest)
	if serviceError, ok := common.IsServiceError(pollErr); !ok ||
		(ok && serviceError.GetHTTPStatusCode() != 404) {
		// fail if the error is not service error or
		// if the error is service error and status code not equals to 404
		helpers.FatalIfError(pollErr)
	}

	fmt.Println("subnet deleted")
}

func getInstance(instanceId *string) (core.Instance, error) {
	req := core.GetInstanceRequest{
		InstanceId:      instanceId,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := computeClient.GetInstance(ctx, req)
	return resp.Instance, err
}

func updateInstance(instanceId *string, displayName *string, ocpus, memoryInGBs *float32,
	details []core.InstanceAgentPluginConfigDetails, disable *bool) (core.UpdateInstanceResponse, error) {
	updateInstanceDetails := core.UpdateInstanceDetails{}
	if displayName != nil && *displayName != "" {
		updateInstanceDetails.DisplayName = displayName
	}
	shapeConfig := core.UpdateInstanceShapeConfigDetails{}
	if ocpus != nil && *ocpus > 0 {
		shapeConfig.Ocpus = ocpus
	}
	if memoryInGBs != nil && *memoryInGBs > 0 {
		shapeConfig.MemoryInGBs = memoryInGBs
	}
	updateInstanceDetails.ShapeConfig = &shapeConfig

	// Oracle Cloud Agent 配置
	if disable != nil && details != nil {
		for i := 0; i < len(details); i++ {
			if *disable {
				details[i].DesiredState = core.InstanceAgentPluginConfigDetailsDesiredStateDisabled
			} else {
				details[i].DesiredState = core.InstanceAgentPluginConfigDetailsDesiredStateEnabled
			}
		}
		agentConfig := core.UpdateInstanceAgentConfigDetails{
			IsMonitoringDisabled:  disable, // 是否禁用监控插件
			IsManagementDisabled:  disable, // 是否禁用管理插件
			AreAllPluginsDisabled: disable, // 是否禁用所有可用的插件（管理和监控插件）
			PluginsConfig:         details,
		}
		updateInstanceDetails.AgentConfig = &agentConfig
	}

	req := core.UpdateInstanceRequest{
		InstanceId:            instanceId,
		UpdateInstanceDetails: updateInstanceDetails,
		RequestMetadata:       getCustomRequestMetadataWithRetryPolicy(),
	}
	return computeClient.UpdateInstance(ctx, req)
}

func instanceAction(instanceId *string, action core.InstanceActionActionEnum) (ins core.Instance, err error) {
	req := core.InstanceActionRequest{
		InstanceId:      instanceId,
		Action:          action,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := computeClient.InstanceAction(ctx, req)
	ins = resp.Instance
	return
}

func changePublicIp(vnics []core.Vnic) (publicIp core.PublicIp, err error) {
	vnic, err := getPrimaryVnic(vnics)
	if err != nil {
		printlnErr("获取主VNIC失败", err.Error())
		return
	}
	fmt.Println("正在获取私有IP...")
	var privateIps []core.PrivateIp
	privateIps, err = getPrivateIps(vnic.Id)
	if err != nil {
		printlnErr("获取私有IP失败", err.Error())
		return
	}
	var privateIp core.PrivateIp
	for _, p := range privateIps {
		if p.IsPrimary != nil && *p.IsPrimary {
			privateIp = p
			break
		}
	}
	if privateIp.Id == nil {
		err = errors.New("未找到主私有IP")
		return
	}

	fmt.Println("正在获取公共IP OCID...")
	publicIp, err = getPublicIpNoRetry(privateIp.Id)
	if err != nil {
		printlnErr("未查到原有公共IP（跳过删除，直接尝试分配新IP）", err.Error())
	} else if publicIp.Id != nil {
		fmt.Println("正在删除公共IP...")
		_, err = deletePublicIp(publicIp.Id)
		if err != nil {
			printlnErr("删除公共IP 失败", err.Error())
		}
		time.Sleep(3 * time.Second)
	}
	fmt.Println("正在创建公共IP...")
	publicIp, err = createPublicIp(privateIp.Id)
	return
}

func getInstanceVnics(instanceId *string) (vnics []core.Vnic, err error) {
	vnicAttachments, _, err := ListVnicAttachments(ctx, computeClient, instanceId, nil)
	if err != nil {
		return
	}
	for _, vnicAttachment := range vnicAttachments {
		vnic, vnicErr := GetVnic(ctx, networkClient, vnicAttachment.VnicId)
		if vnicErr != nil {
			fmt.Printf("GetVnic error: %s\n", vnicErr.Error())
			continue
		}
		vnics = append(vnics, vnic)
	}
	return
}

// 更新指定的VNIC
func updateVnic(vnicId *string) (core.Vnic, error) {
	req := core.UpdateVnicRequest{
		VnicId:            vnicId,
		UpdateVnicDetails: core.UpdateVnicDetails{SkipSourceDestCheck: common.Bool(true)},
		RequestMetadata:   getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := networkClient.UpdateVnic(ctx, req)
	return resp.Vnic, err
}

// 获取指定VNIC的私有IP
func getPrivateIps(vnicId *string) ([]core.PrivateIp, error) {
	req := core.ListPrivateIpsRequest{
		VnicId:          vnicId,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := networkClient.ListPrivateIps(ctx, req)
	if err == nil && (resp.Items == nil || len(resp.Items) == 0) {
		err = errors.New("私有IP为空")
	}
	return resp.Items, err
}

// 获取分配给指定私有IP的公共IP
func getPublicIp(privateIpId *string) (core.PublicIp, error) {
	req := core.GetPublicIpByPrivateIpIdRequest{
		GetPublicIpByPrivateIpIdDetails: core.GetPublicIpByPrivateIpIdDetails{PrivateIpId: privateIpId},
		RequestMetadata:                 getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := networkClient.GetPublicIpByPrivateIpId(ctx, req)
	if err == nil && resp.PublicIp.Id == nil {
		err = errors.New("未分配公共IP")
	}
	return resp.PublicIp, err
}

// 删除公共IP
// 取消分配并删除指定公共IP（临时或保留）
// 如果仅需要取消分配保留的公共IP并将保留的公共IP返回到保留公共IP池，请使用updatePublicIp方法。
func deletePublicIp(publicIpId *string) (core.DeletePublicIpResponse, error) {
	req := core.DeletePublicIpRequest{
		PublicIpId:      publicIpId,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy()}
	return networkClient.DeletePublicIp(ctx, req)
}

// 创建公共IP
// 通过Lifetime指定创建临时公共IP还是保留公共IP。
// 创建临时公共IP，必须指定privateIpId，将临时公共IP分配给指定私有IP。
// 创建保留公共IP，可以不指定privateIpId。稍后可以使用updatePublicIp方法分配给私有IP。
func createPublicIp(privateIpId *string) (core.PublicIp, error) {
	var publicIp core.PublicIp
	req := core.CreatePublicIpRequest{
		CreatePublicIpDetails: core.CreatePublicIpDetails{
			CompartmentId: common.String(oracle.Tenancy),
			Lifetime:      core.CreatePublicIpDetailsLifetimeEphemeral,
			PrivateIpId:   privateIpId,
		},
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := networkClient.CreatePublicIp(ctx, req)
	publicIp = resp.PublicIp
	return publicIp, err
}

type ipPairInfo struct {
	PrivateIp core.PrivateIp
	PublicIp  core.PublicIp
	HasPublic bool
}

// 获取实例主 VNIC
func getPrimaryVnic(vnics []core.Vnic) (core.Vnic, error) {
	if len(vnics) == 0 {
		return core.Vnic{}, errors.New("未找到可用VNIC")
	}
	for _, v := range vnics {
		if v.IsPrimary != nil && *v.IsPrimary {
			return v, nil
		}
	}
	return vnics[0], nil
}

// 获取分配给指定私有IP的公共IP（不触发404重试，用于快速查询）
func getPublicIpNoRetry(privateIpId *string) (core.PublicIp, error) {
	req := core.GetPublicIpByPrivateIpIdRequest{
		GetPublicIpByPrivateIpIdDetails: core.GetPublicIpByPrivateIpIdDetails{
			PrivateIpId: privateIpId,
		},
	}
	resp, err := networkClient.GetPublicIpByPrivateIpId(ctx, req)
	if err == nil && resp.PublicIp.Id == nil {
		err = errors.New("未分配公共IP")
	}
	return resp.PublicIp, err
}

// 为指定VNIC创建辅助私有IPv4
func createPrivateIp(vnicId *string) (core.PrivateIp, error) {
	req := core.CreatePrivateIpRequest{
		CreatePrivateIpDetails: core.CreatePrivateIpDetails{
			VnicId: vnicId,
		},
	}
	resp, err := networkClient.CreatePrivateIp(ctx, req)
	return resp.PrivateIp, err
}

// 删除指定辅助私有IPv4
func deletePrivateIp(privateIpId *string) (core.DeletePrivateIpResponse, error) {
	req := core.DeletePrivateIpRequest{
		PrivateIpId: privateIpId,
	}
	return networkClient.DeletePrivateIp(ctx, req)
}

// 创建预留公共IPv4并绑定到指定私有IP
func createReservedPublicIp(compartmentId *string, privateIpId *string) (core.PublicIp, error) {
	if compartmentId == nil || *compartmentId == "" {
		compartmentId = common.String(oracle.Tenancy)
	}
	req := core.CreatePublicIpRequest{
		CreatePublicIpDetails: core.CreatePublicIpDetails{
			CompartmentId: compartmentId,
			Lifetime:      core.CreatePublicIpDetailsLifetimeReserved,
			PrivateIpId:   privateIpId,
		},
	}
	resp, err := networkClient.CreatePublicIp(ctx, req)
	return resp.PublicIp, err
}

// 获取主VNIC下的所有私有IP及对应公网IP
func listVnicIpPairs(vnicId *string) ([]ipPairInfo, error) {
	privateIps, err := getPrivateIps(vnicId)
	if err != nil {
		return nil, err
	}
	var primaryList []ipPairInfo
	var secondaryList []ipPairInfo
	for _, p := range privateIps {
		info := ipPairInfo{PrivateIp: p}
		pub, pubErr := getPublicIpNoRetry(p.Id)
		if pubErr == nil && pub.IpAddress != nil && *pub.IpAddress != "" {
			info.PublicIp = pub
			info.HasPublic = true
		}
		if p.IsPrimary != nil && *p.IsPrimary {
			primaryList = append(primaryList, info)
		} else {
			secondaryList = append(secondaryList, info)
		}
	}
	return append(primaryList, secondaryList...), nil
}

// 打印服务器 Netplan 追加命令（自动兼容新机/老机）和出口测试命令
func printNetplanCommands(privIps []string) {
	if len(privIps) == 0 {
		return
	}
	fmt.Printf("\n" + cCyan + "=== 服务器端 Netplan 一键绑定命令（复制到 SSH 执行）===" + cReset + "\n")
	fmt.Println(`IFACE=$(ip -4 -o addr show | awk '/inet 10\.0\./{print $2; exit}')`)
	fmt.Println(`MASK=$(ip -4 -o addr show | awk '/inet 10\.0\./{split($4,a,"/"); print a[2]; exit}')`)
	fmt.Println(`if [ ! -f /etc/netplan/60-secondary-ips.yaml ]; then printf "network:\n  version: 2\n  ethernets:\n    %s:\n      dhcp4: true\n      addresses:\n" "$IFACE" | sudo tee /etc/netplan/60-secondary-ips.yaml > /dev/null; fi`)
	for _, ip := range privIps {
		fmt.Printf("sudo grep -q \"%s/\" /etc/netplan/60-secondary-ips.yaml || echo \"        - %s/${MASK}\" | sudo tee -a /etc/netplan/60-secondary-ips.yaml\n", ip, ip)
	}
	fmt.Println("sudo chmod 600 /etc/netplan/60-secondary-ips.yaml")
	fmt.Println("sudo cat /etc/netplan/60-secondary-ips.yaml")
	fmt.Println("sudo netplan try")

	fmt.Printf("\n" + cCyan + "=== 出口公网IP验证命令 ===" + cReset + "\n")
	fmt.Printf("for ip in %s; do\n", strings.Join(privIps, " "))
	fmt.Println(`  printf "%-15s -> %s\n" "$ip" "$(curl -s --interface "$ip" --max-time 3 https://api.ipify.org || echo '无法出网')"`)
	fmt.Println("done")
}

// 管理实例附加 IPv4（查看 / 批量添加并绑定预留公网IP / 删除）
func manageSecondaryIps(ins core.Instance, vnics []core.Vnic) {
	vnic, err := getPrimaryVnic(vnics)
	if err != nil {
		printlnErr("获取主VNIC失败", err.Error())
		time.Sleep(1 * time.Second)
		return
	}

	compartmentId := ins.CompartmentId
	if compartmentId == nil || *compartmentId == "" {
		compartmentId = common.String(oracle.Tenancy)
	}

	for {
		fmt.Println("正在获取当前实例全部 IPv4 信息...")
		pairs, err := listVnicIpPairs(vnic.Id)
		if err != nil {
			printlnErr("获取IPv4列表失败", err.Error())
			fmt.Print("按回车键返回...")
			readLine()
			return
		}

		primaryCount := 0
		secondaryCount := 0
		fmt.Printf("\n" + cGreen + "实例附加 IPv4 管理" + cReset + "\n(当前账号: %s | 实例: %s)\n\n", oracleSection.Name(), *ins.DisplayName)
		fmt.Println("------------------------------------------------------------")
		fmt.Printf("%s  %s  %s  %s  %s\n", padRight("序号", 4), padRight("类型", 6), padRight("内网IP", 16), padRight("公网IP", 16), "公网类型")
		for i, item := range pairs {
			ipType := "附加IP"
			if item.PrivateIp.IsPrimary != nil && *item.PrivateIp.IsPrimary {
				ipType = "主IP"
				primaryCount++
			} else {
				secondaryCount++
			}
			privAddr := ptrStr(item.PrivateIp.IpAddress)
			pubAddr := "未绑定"
			pubLifetime := "-"
			if item.HasPublic && item.PublicIp.IpAddress != nil {
				pubAddr = *item.PublicIp.IpAddress
				pubLifetime = string(item.PublicIp.Lifetime)
			}
			fmt.Printf("%s  %s  %s  %s  %s\n", padRight(strconv.Itoa(i+1), 4), padRight(ipType, 6), padRight(privAddr, 16), padRight(pubAddr, 16), pubLifetime)
		}
		fmt.Println("------------------------------------------------------------")
		fmt.Printf("共 %d 个 IPv4（主IP: %d, 附加IP: %d）\n", len(pairs), primaryCount, secondaryCount)
		fmt.Printf("\n%s1: 添加附加IPv4(绑预留IP)   2: 删除指定附加IPv4%s\n", cGreen, cReset)
		fmt.Printf("%s3: 生成Netplan绑定命令      4: 云助手一键应用Netplan   0: 返回%s\n", cGreen, cReset)

		fmt.Print("\n请输入需要执行操作的序号: ")
		input := readLine()
		if input == "" || input == "0" {
			return
		}

		switch input {
		case "1":
			fmt.Print("请输入要新增的附加IP数量 (建议1~2, 单次上限10, 直接回车取消): ")
			countStr := readLine()
			if countStr == "" {
				continue
			}
			count, convErr := strconv.Atoi(countStr)
			if convErr != nil || count < 1 || count > 10 {
				fmt.Printf(cRed + "输入错误！请输入 1~10 之间的整数。" + cReset + "\n")
				time.Sleep(1 * time.Second)
				continue
			}

			fmt.Printf("确定为实例 [%s] 新增 %d 个附加内网IP并一对一绑定预留公网IP？(输入 y 并回车): ", ptrStr(ins.DisplayName), count)
			confirm := readLine()
			if !strings.EqualFold(confirm, "y") {
				continue
			}

			type addedItem struct {
				PrivIp string
				PubIp  string
			}
			var addedList []addedItem
			var addedPrivIps []string

			for i := 0; i < count; i++ {
				fmt.Printf("\n[%d/%d] 正在创建辅助内网IP...\n", i+1, count)
				priv, privErr := createPrivateIp(vnic.Id)
				if privErr != nil {
					printlnErr(fmt.Sprintf("[%d/%d] 创建辅助内网IP失败", i+1, count), privErr.Error())
					break
				}
				privAddr := ""
				if priv.IpAddress != nil {
					privAddr = *priv.IpAddress
				}
				fmt.Printf("  -> 辅助内网IP创建成功: %s\n", privAddr)

				fmt.Printf("[%d/%d] 正在申请预留公网IP并绑定到 %s ...\n", i+1, count, privAddr)
				pub, pubErr := createReservedPublicIp(compartmentId, priv.Id)
				if pubErr != nil {
					printlnErr(fmt.Sprintf("[%d/%d] 申请或绑定预留公网IP失败，正在回滚删除刚创建的内网IP", i+1, count), pubErr.Error())
					_, delErr := deletePrivateIp(priv.Id)
					if delErr != nil {
						printlnErr("回滚删除辅助内网IP失败，请手动检查", delErr.Error())
					} else {
						fmt.Println("  -> 已自动回滚删除空白辅助内网IP")
					}
					break
				}
				pubAddr := ""
				if pub.IpAddress != nil {
					pubAddr = *pub.IpAddress
				}
				fmt.Printf(cGreen + "  -> 绑定成功! 内网IP: %s  <==>  公网IP: %s" + cReset + "\n", privAddr, pubAddr)
				addedList = append(addedList, addedItem{PrivIp: privAddr, PubIp: pubAddr})
				addedPrivIps = append(addedPrivIps, privAddr)

				if i < count-1 {
					time.Sleep(2 * time.Second)
				}
			}

			if len(addedList) > 0 {
				fmt.Printf("\n" + cGreen + "=== 本次新增 IP 对照表（成功 %d/%d 个）===" + cReset + "\n", len(addedList), count)
				tw := new(tabwriter.Writer)
				tw.Init(os.Stdout, 4, 8, 2, ' ', 0)
				fmt.Fprintf(tw, "%s\t%s\n", "内网IP", "公网IP")
				for _, item := range addedList {
					fmt.Fprintf(tw, "%s\t%s\n", item.PrivIp, item.PubIp)
				}
				tw.Flush()
				printNetplanCommands(addedPrivIps)
				fmt.Print("\n是否通过免SSH云助手自动写入Netplan并验证出口？(输入 y 执行, 其他键跳过): ")
				if strings.EqualFold(readLine(), "y") {
					script := buildNetplanApplyScript(addedPrivIps)
					executeAndPrintAgentCommand(ins, "netplan-apply", script, 90)
				}
			}
			pauseEnter("\n按回车键刷新 IP 列表...")

		case "2":
			if secondaryCount == 0 {
				fmt.Printf(cRed + "当前实例没有可删除的附加IP。" + cReset + "\n")
				time.Sleep(1 * time.Second)
				continue
			}
			fmt.Print("请输入要删除的附加IP序号 (只能删类型为\"附加IP\"的条目, 直接回车取消): ")
			idxStr := readLine()
			if idxStr == "" {
				continue
			}
			idx, convErr := strconv.Atoi(idxStr)
			if convErr != nil || idx < 1 || idx > len(pairs) {
				fmt.Printf(cRed + "序号输入错误！" + cReset + "\n")
				time.Sleep(1 * time.Second)
				continue
			}
			target := pairs[idx-1]
			if target.PrivateIp.IsPrimary != nil && *target.PrivateIp.IsPrimary {
				fmt.Printf(cRed + "不允许删除主IP！请选择类型为\"附加IP\"的序号。" + cReset + "\n")
				time.Sleep(1 * time.Second)
				continue
			}

			privAddr := ""
			if target.PrivateIp.IpAddress != nil {
				privAddr = *target.PrivateIp.IpAddress
			}
			pubAddr := "无"
			if target.HasPublic && target.PublicIp.IpAddress != nil {
				pubAddr = *target.PublicIp.IpAddress
			}

			fmt.Printf("确定删除附加内网IP [%s] 及其绑定的预留公网IP [%s]？(输入 y 并回车): ", privAddr, pubAddr)
			confirm := readLine()
			if !strings.EqualFold(confirm, "y") {
				continue
			}

			if target.HasPublic && target.PublicIp.Id != nil {
				fmt.Printf("正在删除并释放预留公网IP %s ...\n", pubAddr)
				_, delPubErr := deletePublicIp(target.PublicIp.Id)
				if delPubErr != nil {
					printlnErr("删除预留公网IP失败", delPubErr.Error())
					pauseEnter("按回车键继续...")
					continue
				}
				time.Sleep(1 * time.Second)
			}

			fmt.Printf("正在删除辅助内网IP %s ...\n", privAddr)
			_, delPrivErr := deletePrivateIp(target.PrivateIp.Id)
			if delPrivErr != nil {
				printlnErr("删除辅助内网IP失败", delPrivErr.Error())
			} else {
				fmt.Printf(cGreen + "删除成功！提示：如需彻底清理，请同步从服务器 /etc/netplan/60-secondary-ips.yaml 移除 %s。" + cReset + "\n", privAddr)
			}
			fmt.Print("按回车键刷新 IP 列表...")
			readLine()

		case "3":
			var secIps []string
			for _, item := range pairs {
				if (item.PrivateIp.IsPrimary == nil || !*item.PrivateIp.IsPrimary) && item.PrivateIp.IpAddress != nil {
					secIps = append(secIps, *item.PrivateIp.IpAddress)
				}
			}
			if len(secIps) == 0 {
				fmt.Printf("%s当前实例暂无附加IP。%s\n", cRed, cReset)
				time.Sleep(1 * time.Second)
				continue
			}
			printNetplanCommands(secIps)
			pauseEnter("\n按回车键返回列表...")

		case "4":
			var secIps []string
			for _, item := range pairs {
				if (item.PrivateIp.IsPrimary == nil || !*item.PrivateIp.IsPrimary) && item.PrivateIp.IpAddress != nil {
					secIps = append(secIps, *item.PrivateIp.IpAddress)
				}
			}
			if len(secIps) == 0 {
				fmt.Printf("%s当前实例暂无附加IP。%s\n", cRed, cReset)
				time.Sleep(1 * time.Second)
				continue
			}
			fmt.Printf("即将通过云助手把以下 %d 个附加IP写入 Netplan 并立即生效（不需SSH）: %s\n确定执行? (输入 y 并回车): ", len(secIps), strings.Join(secIps, ", "))
			if strings.EqualFold(readLine(), "y") {
				script := buildNetplanApplyScript(secIps)
				executeAndPrintAgentCommand(ins, "netplan-apply-all", script, 90)
				pauseEnter("\n按回车键返回列表...")
			}

		default:
			fmt.Printf(cRed + "输入错误，请重新输入！" + cReset + "\n")
			time.Sleep(1 * time.Second)
		}
	}
}

// 更新保留公共IP
// 1. 将保留的公共IP分配给指定的私有IP。如果该公共IP已经分配给私有IP，会取消分配，然后重新分配给指定的私有IP。
// 2. PrivateIpId设置为空字符串，公共IP取消分配到关联的私有IP。
func updatePublicIp(publicIpId *string, privateIpId *string) (core.PublicIp, error) {
	req := core.UpdatePublicIpRequest{
		PublicIpId: publicIpId,
		UpdatePublicIpDetails: core.UpdatePublicIpDetails{
			PrivateIpId: privateIpId,
		},
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := networkClient.UpdatePublicIp(ctx, req)
	return resp.PublicIp, err
}

// 根据实例OCID获取公共IP
func getInstancePublicIps(instanceId *string) (ips []string, err error) {
	// 多次尝试，避免刚抢购到实例，实例正在预配获取不到公共IP。
	var ins core.Instance
	for i := 0; i < 100; i++ {
		if ins.LifecycleState != core.InstanceLifecycleStateRunning {
			ins, err = getInstance(instanceId)
			if err != nil {
				continue
			}
			if ins.LifecycleState == core.InstanceLifecycleStateTerminating || ins.LifecycleState == core.InstanceLifecycleStateTerminated {
				err = errors.New("实例已终止😔")
				return
			}
			// if ins.LifecycleState != core.InstanceLifecycleStateRunning {
			// 	continue
			// }
		}

		var vnicAttachments []core.VnicAttachment
		vnicAttachments, _, err = ListVnicAttachments(ctx, computeClient, instanceId, nil)
		if err != nil {
			continue
		}
		if len(vnicAttachments) > 0 {
			for _, vnicAttachment := range vnicAttachments {
				vnic, vnicErr := GetVnic(ctx, networkClient, vnicAttachment.VnicId)
				if vnicErr != nil {
					printf("GetVnic error: %s\n", vnicErr.Error())
					continue
				}
				if vnic.PublicIp != nil && *vnic.PublicIp != "" {
					ips = append(ips, *vnic.PublicIp)
				}
			}
			return
		}
		time.Sleep(3 * time.Second)
	}
	return
}

// 列出引导卷
func getBootVolumes(availabilityDomain *string) ([]core.BootVolume, error) {
	req := core.ListBootVolumesRequest{
		AvailabilityDomain: availabilityDomain,
		CompartmentId:      common.String(oracle.Tenancy),
		RequestMetadata:    getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := storageClient.ListBootVolumes(ctx, req)
	return resp.Items, err
}

// 获取指定引导卷
func getBootVolume(bootVolumeId *string) (core.BootVolume, error) {
	req := core.GetBootVolumeRequest{
		BootVolumeId:    bootVolumeId,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := storageClient.GetBootVolume(ctx, req)
	return resp.BootVolume, err
}

// 更新引导卷
func updateBootVolume(bootVolumeId *string, sizeInGBs *int64, vpusPerGB *int64) (core.BootVolume, error) {
	updateBootVolumeDetails := core.UpdateBootVolumeDetails{}
	if sizeInGBs != nil {
		updateBootVolumeDetails.SizeInGBs = sizeInGBs
	}
	if vpusPerGB != nil {
		updateBootVolumeDetails.VpusPerGB = vpusPerGB
	}
	req := core.UpdateBootVolumeRequest{
		BootVolumeId:            bootVolumeId,
		UpdateBootVolumeDetails: updateBootVolumeDetails,
		RequestMetadata:         getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := storageClient.UpdateBootVolume(ctx, req)
	return resp.BootVolume, err
}

// 删除引导卷
func deleteBootVolume(bootVolumeId *string) (*http.Response, error) {
	req := core.DeleteBootVolumeRequest{
		BootVolumeId:    bootVolumeId,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := storageClient.DeleteBootVolume(ctx, req)
	return resp.RawResponse, err
}

// 分离引导卷
func detachBootVolume(bootVolumeAttachmentId *string) (*http.Response, error) {
	req := core.DetachBootVolumeRequest{
		BootVolumeAttachmentId: bootVolumeAttachmentId,
		RequestMetadata:        getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := computeClient.DetachBootVolume(ctx, req)
	return resp.RawResponse, err
}

// 获取引导卷附件
func listBootVolumeAttachments(availabilityDomain, compartmentId, bootVolumeId *string) ([]core.BootVolumeAttachment, error) {
	req := core.ListBootVolumeAttachmentsRequest{
		AvailabilityDomain: availabilityDomain,
		CompartmentId:      compartmentId,
		BootVolumeId:       bootVolumeId,
		RequestMetadata:    getCustomRequestMetadataWithRetryPolicy(),
	}
	resp, err := computeClient.ListBootVolumeAttachments(ctx, req)
	return resp.Items, err
}

func sendMessage(name, text string) (msg Message, err error) {
	if token != "" && chat_id != "" {
		data := url.Values{
			"parse_mode": {"Markdown"},
			"chat_id":    {chat_id},
			"text":       {"🔰*甲骨文通知* " + name + "\n" + text},
		}
		var req *http.Request
		req, err = http.NewRequest(http.MethodPost, sendMessageUrl, strings.NewReader(data.Encode()))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		client := common.BaseClient{HTTPClient: &http.Client{}}
		setProxyOrNot(&client)
		var resp *http.Response
		resp, err = client.HTTPClient.Do(req)
		if err != nil {
			return
		}
		var body []byte
		body, err = ioutil.ReadAll(resp.Body)
		if err != nil {
			return
		}
		err = json.Unmarshal(body, &msg)
		if err != nil {
			return
		}
		if !msg.OK {
			err = errors.New(msg.Description)
			return
		}
	}
	return
}

func editMessage(messageId int, name, text string) (msg Message, err error) {
	if token != "" && chat_id != "" {
		data := url.Values{
			"parse_mode": {"Markdown"},
			"chat_id":    {chat_id},
			"message_id": {strconv.Itoa(messageId)},
			"text":       {"🔰*甲骨文通知* " + name + "\n" + text},
		}
		var req *http.Request
		req, err = http.NewRequest(http.MethodPost, editMessageUrl, strings.NewReader(data.Encode()))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		client := common.BaseClient{HTTPClient: &http.Client{}}
		setProxyOrNot(&client)
		var resp *http.Response
		resp, err = client.HTTPClient.Do(req)
		if err != nil {
			return
		}
		var body []byte
		body, err = ioutil.ReadAll(resp.Body)
		if err != nil {
			return
		}
		err = json.Unmarshal(body, &msg)
		if err != nil {
			return
		}
		if !msg.OK {
			err = errors.New(msg.Description)
			return
		}

	}
	return
}

func setProxyOrNot(client *common.BaseClient) {
	if proxy != "" {
		proxyURL, err := url.Parse(proxy)
		if err != nil {
			printlnErr("URL parse failed", err.Error())
			return
		}
		client.HTTPClient = &http.Client{
			Transport: &http.Transport{
				Proxy: http.ProxyURL(proxyURL),
			},
		}
	}
}

func getInstanceState(state core.InstanceLifecycleStateEnum) string {
	var friendlyState string
	switch state {
	case core.InstanceLifecycleStateMoving:
		friendlyState = "正在移动"
	case core.InstanceLifecycleStateProvisioning:
		friendlyState = "正在预配"
	case core.InstanceLifecycleStateRunning:
		friendlyState = "正在运行"
	case core.InstanceLifecycleStateStarting:
		friendlyState = "正在启动"
	case core.InstanceLifecycleStateStopping:
		friendlyState = "正在停止"
	case core.InstanceLifecycleStateStopped:
		friendlyState = "已停止　"
	case core.InstanceLifecycleStateTerminating:
		friendlyState = "正在终止"
	case core.InstanceLifecycleStateTerminated:
		friendlyState = "已终止　"
	default:
		friendlyState = string(state)
	}
	return friendlyState
}

func getBootVolumeState(state core.BootVolumeLifecycleStateEnum) string {
	var friendlyState string
	switch state {
	case core.BootVolumeLifecycleStateProvisioning:
		friendlyState = "正在预配"
	case core.BootVolumeLifecycleStateRestoring:
		friendlyState = "正在恢复"
	case core.BootVolumeLifecycleStateAvailable:
		friendlyState = "可用　　"
	case core.BootVolumeLifecycleStateTerminating:
		friendlyState = "正在终止"
	case core.BootVolumeLifecycleStateTerminated:
		friendlyState = "已终止　"
	case core.BootVolumeLifecycleStateFaulty:
		friendlyState = "故障　　"
	default:
		friendlyState = string(state)
	}
	return friendlyState
}

func fmtDuration(d time.Duration) string {
	if d.Seconds() < 1 {
		return "< 1 秒"
	}
	var buffer bytes.Buffer
	//days := int(d.Hours() / 24)
	//hours := int(math.Mod(d.Hours(), 24))
	//minutes := int(math.Mod(d.Minutes(), 60))
	//seconds := int(math.Mod(d.Seconds(), 60))

	days := int(d / (time.Hour * 24))
	hours := int((d % (time.Hour * 24)).Hours())
	minutes := int((d % time.Hour).Minutes())
	seconds := int((d % time.Minute).Seconds())

	if days > 0 {
		buffer.WriteString(fmt.Sprintf("%d 天 ", days))
	}
	if hours > 0 {
		buffer.WriteString(fmt.Sprintf("%d 时 ", hours))
	}
	if minutes > 0 {
		buffer.WriteString(fmt.Sprintf("%d 分 ", minutes))
	}
	if seconds > 0 {
		buffer.WriteString(fmt.Sprintf("%d 秒", seconds))
	}
	return buffer.String()
}

func printf(format string, a ...interface{}) {
	fmt.Printf("%s ", time.Now().Format("2006-01-02 15:04:05"))
	fmt.Printf(format, a...)
}

func printlnErr(desc, detail string) {
	fmt.Printf("%sError: %s. %s%s\n", cRed, desc, detail, cReset)
}

func getCustomRequestMetadataWithRetryPolicy() common.RequestMetadata {
	return common.RequestMetadata{
		RetryPolicy: getCustomRetryPolicy(),
	}
}

func getCustomRetryPolicy() *common.RetryPolicy {
	// how many times to do the retry
	attempts := uint(3)
	// retry for all non-200 status code
	retryOnAllNon200ResponseCodes := func(r common.OCIOperationResponse) bool {
		if r.Response == nil || r.Response.HTTPResponse() == nil {
			return true
		}
		return !(r.Error == nil && 199 < r.Response.HTTPResponse().StatusCode && r.Response.HTTPResponse().StatusCode < 300)
	}
	policy := common.NewRetryPolicyWithOptions(
		// only base off DefaultRetryPolicyWithoutEventualConsistency() if we're not handling eventual consistency
		common.WithConditionalOption(!false, common.ReplaceWithValuesFromRetryPolicy(common.DefaultRetryPolicyWithoutEventualConsistency())),
		common.WithMaximumNumberAttempts(attempts),
		common.WithShouldRetryOperation(retryOnAllNon200ResponseCodes))
	return &policy
}

func command(cmd string) {
	res := strings.Fields(cmd)
	if len(res) > 0 {
		fmt.Println("执行命令:", strings.Join(res, " "))
		name := res[0]
		arg := res[1:]
		out, err := exec.Command(name, arg...).CombinedOutput()
		if err == nil {
			fmt.Println(string(out))
		} else {
			fmt.Println(err)
		}
	}
}


// ==================== 控制台兼容与通用辅助函数 ====================

// 初始化终端颜色支持（在不支持 ANSI 的 Windows 传统 cmd 中自动关闭转义码）
func initConsoleColors() {
	if runtime.GOOS != "windows" {
		return
	}
	if os.Getenv("WT_SESSION") != "" ||
		os.Getenv("ANSICON") != "" ||
		strings.EqualFold(os.Getenv("ConEmuANSI"), "ON") ||
		os.Getenv("TERM_PROGRAM") != "" ||
		os.Getenv("TERM") != "" {
		return
	}
	cReset = ""
	cRed = ""
	cGreen = ""
	cYellow = ""
	cCyan = ""
}

// 统一读取一行用户输入（自动处理 Windows \r\n、首尾空格与包含空格的命令）
func readLine() string {
	if stdinReader == nil {
		stdinReader = bufio.NewReader(os.Stdin)
	}
	line, err := stdinReader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return ""
	}
	return strings.TrimSpace(line)
}

func pauseEnter(msg string) {
	if msg != "" {
		fmt.Print(msg)
	}
	readLine()
}

func pauseOnWindowsExit() {
	if runtime.GOOS == "windows" {
		fmt.Print("\n按回车键退出...")
		readLine()
	}
}

func ptrStr(s *string) string {
	if s == nil || *s == "" {
		return "-"
	}
	return *s
}

func ptrFloat32(f *float32) string {
	if f == nil {
		return "-"
	}
	return fmt.Sprintf("%g", *f)
}

func ptrBool(b *bool) string {
	if b == nil {
		return "-"
	}
	return strconv.FormatBool(*b)
}

// 计算字符串在等宽终端中的显示宽度（中文/全角字符按 2 列计算）
func strWidth(s string) int {
	w := 0
	for _, r := range s {
		if r > 127 {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func padRight(s string, width int) string {
	w := strWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

func truncateWidth(s string, maxW int) string {
	if strWidth(s) <= maxW {
		return s
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := 1
		if r > 127 {
			rw = 2
		}
		if w+rw > maxW-2 {
			b.WriteString("..")
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return b.String()
}

// ==================== 功能 A：安全列表（防火墙端口）一键管理 ====================

func listAllSecurityLists(vcnID *string) ([]core.SecurityList, error) {
	var all []core.SecurityList
	var nextPage *string
	for {
		req := core.ListSecurityListsRequest{
			CompartmentId:   common.String(oracle.Tenancy),
			VcnId:           vcnID,
			Limit:           common.Int(100),
			Page:            nextPage,
			RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
		}
		resp, err := networkClient.ListSecurityLists(ctx, req)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Items...)
		if resp.OpcNextPage == nil || len(resp.Items) == 0 {
			break
		}
		nextPage = resp.OpcNextPage
	}
	return all, nil
}

func formatProtocolName(proto string) string {
	switch strings.ToLower(proto) {
	case "all":
		return "ALL"
	case "6":
		return "TCP"
	case "17":
		return "UDP"
	case "1":
		return "ICMP"
	default:
		return proto
	}
}

func formatIngressPortRange(rule core.IngressSecurityRule) string {
	proto := ""
	if rule.Protocol != nil {
		proto = strings.ToLower(*rule.Protocol)
	}
	if proto == "all" {
		return "全部"
	}
	if rule.TcpOptions != nil && rule.TcpOptions.DestinationPortRange != nil {
		pr := rule.TcpOptions.DestinationPortRange
		if pr.Min != nil && pr.Max != nil {
			if *pr.Min == *pr.Max {
				return strconv.Itoa(*pr.Min)
			}
			return fmt.Sprintf("%d-%d", *pr.Min, *pr.Max)
		}
	}
	if rule.UdpOptions != nil && rule.UdpOptions.DestinationPortRange != nil {
		pr := rule.UdpOptions.DestinationPortRange
		if pr.Min != nil && pr.Max != nil {
			if *pr.Min == *pr.Max {
				return strconv.Itoa(*pr.Min)
			}
			return fmt.Sprintf("%d-%d", *pr.Min, *pr.Max)
		}
	}
	if rule.IcmpOptions != nil && rule.IcmpOptions.Type != nil {
		if rule.IcmpOptions.Code != nil {
			return fmt.Sprintf("type=%d,code=%d", *rule.IcmpOptions.Type, *rule.IcmpOptions.Code)
		}
		return fmt.Sprintf("type=%d", *rule.IcmpOptions.Type)
	}
	return "全部"
}

func parsePortRange(s string) (minP, maxP int, err error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "-") {
		parts := strings.SplitN(s, "-", 2)
		minP, err = strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			return 0, 0, errors.New("起始端口格式错误")
		}
		maxP, err = strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil {
			return 0, 0, errors.New("结束端口格式错误")
		}
	} else {
		minP, err = strconv.Atoi(s)
		if err != nil {
			return 0, 0, errors.New("端口格式错误，请输入如 443 或 10000-20000")
		}
		maxP = minP
	}
	if minP < 1 || maxP > 65535 || minP > maxP {
		return 0, 0, errors.New("端口范围必须在 1~65535 且起始端口<=结束端口")
	}
	return minP, maxP, nil
}

func manageSecurityLists() {
	for {
		fmt.Println("\n正在获取 VCN 与安全列表...")
		vcns, err := listVcns(ctx, networkClient)
		if err != nil {
			printlnErr("获取 VCN 失败", err.Error())
			pauseEnter("按回车键返回主菜单...")
			return
		}
		if len(vcns) == 0 {
			fmt.Printf("%s当前账号在 %s 下没有 VCN。%s\n", cYellow, oracle.Region, cReset)
			pauseEnter("按回车键返回主菜单...")
			return
		}

		type slEntry struct {
			VcnName string
			SL      core.SecurityList
		}
		var entries []slEntry
		for _, vcn := range vcns {
			sls, err := listAllSecurityLists(vcn.Id)
			if err != nil {
				printlnErr("获取安全列表失败("+ptrStr(vcn.DisplayName)+")", err.Error())
				continue
			}
			for _, sl := range sls {
				entries = append(entries, slEntry{VcnName: ptrStr(vcn.DisplayName), SL: sl})
			}
		}
		if len(entries) == 0 {
			fmt.Printf("%s未找到任何安全列表。%s\n", cYellow, cReset)
			pauseEnter("按回车键返回主菜单...")
			return
		}

		fmt.Printf("\n%s安全列表（防火墙）列表%s\n(当前账号: %s | 区域: %s)\n\n", cGreen, cReset, oracleSection.Name(), oracle.Region)
		fmt.Printf("%s  %s  %s  %s\n", padRight("序号", 4), padRight("所属VCN", 18), padRight("安全列表名称", 26), "入站规则数")
		fmt.Println("------------------------------------------------------------------")
		for i, e := range entries {
			fmt.Printf("%s  %s  %s  %d\n",
				padRight(strconv.Itoa(i+1), 4),
				padRight(truncateWidth(e.VcnName, 18), 18),
				padRight(truncateWidth(ptrStr(e.SL.DisplayName), 26), 26),
				len(e.SL.IngressSecurityRules))
		}
		fmt.Println("------------------------------------------------------------------")
		fmt.Print("请输入安全列表序号进入管理 (直接回车返回主菜单): ")
		in := readLine()
		if in == "" || in == "0" {
			return
		}
		idx, convErr := strconv.Atoi(in)
		if convErr != nil || idx < 1 || idx > len(entries) {
			fmt.Printf("%s序号输入错误。%s\n", cRed, cReset)
			time.Sleep(1 * time.Second)
			continue
		}
		manageSingleSecurityList(entries[idx-1].SL.Id)
	}
}

func manageSingleSecurityList(slId *string) {
	for {
		fmt.Println("\n正在读取入站安全规则...")
		getResp, err := networkClient.GetSecurityList(ctx, core.GetSecurityListRequest{
			SecurityListId:  slId,
			RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
		})
		if err != nil {
			printlnErr("获取安全列表详情失败", err.Error())
			pauseEnter("按回车键返回...")
			return
		}
		sl := getResp.SecurityList
		rules := sl.IngressSecurityRules

		fmt.Printf("\n%s入站规则管理: %s%s\n", cGreen, ptrStr(sl.DisplayName), cReset)
		fmt.Println("----------------------------------------------------------------------")
		fmt.Printf("%s  %s  %s  %s  %s\n", padRight("序号", 4), padRight("协议", 5), padRight("源CIDR", 17), padRight("目标端口", 12), "备注")
		fmt.Println("----------------------------------------------------------------------")
		for i, r := range rules {
			fmt.Printf("%s  %s  %s  %s  %s\n",
				padRight(strconv.Itoa(i+1), 4),
				padRight(formatProtocolName(ptrStr(r.Protocol)), 5),
				padRight(ptrStr(r.Source), 17),
				padRight(formatIngressPortRange(r), 12),
				truncateWidth(ptrStr(r.Description), 20))
		}
		fmt.Println("----------------------------------------------------------------------")
		fmt.Printf("共 %d 条入站规则\n\n", len(rules))
		fmt.Printf("%s1: 放行指定端口/端口段(TCP/UDP/ALL)   2: 一键放行全部流量(ALL)%s\n", cGreen, cReset)
		fmt.Printf("%s3: 删除指定入站规则                   0: 返回列表%s\n", cGreen, cReset)
		fmt.Print("\n请输入操作序号: ")
		op := readLine()
		if op == "" || op == "0" {
			return
		}

		switch op {
		case "1":
			fmt.Print("请选择协议 (1: TCP, 2: UDP, 3: TCP+UDP, 直接回车取消): ")
			pChoice := readLine()
			if pChoice == "" {
				continue
			}
			if pChoice != "1" && pChoice != "2" && pChoice != "3" {
				fmt.Printf("%s协议选择错误。%s\n", cRed, cReset)
				continue
			}
			fmt.Print("请输入端口或端口段 (如 443 或 10000-20000): ")
			portStr := readLine()
			minP, maxP, pErr := parsePortRange(portStr)
			if pErr != nil {
				printlnErr("端口无效", pErr.Error())
				continue
			}
			fmt.Print("请输入来源 IP/CIDR (直接回车默认 0.0.0.0/0, 仅放行单IP可填 x.x.x.x/32): ")
			srcCidr := readLine()
			if srcCidr == "" {
				srcCidr = "0.0.0.0/0"
			} else if !strings.Contains(srcCidr, "/") {
				srcCidr = srcCidr + "/32"
			}
			fmt.Print("请输入规则备注 (可选, 如 3x-ui 或 socks5, 直接回车留空): ")
			desc := readLine()

			newRules := make([]core.IngressSecurityRule, len(rules))
			copy(newRules, rules)
			addDesc := func() *string {
				if desc == "" {
					return nil
				}
				return common.String(desc)
			}
			if pChoice == "1" || pChoice == "3" {
				newRules = append(newRules, core.IngressSecurityRule{
					Protocol:    common.String("6"),
					Source:      common.String(srcCidr),
					Description: addDesc(),
					TcpOptions: &core.TcpOptions{
						DestinationPortRange: &core.PortRange{Min: common.Int(minP), Max: common.Int(maxP)},
					},
				})
			}
			if pChoice == "2" || pChoice == "3" {
				newRules = append(newRules, core.IngressSecurityRule{
					Protocol:    common.String("17"),
					Source:      common.String(srcCidr),
					Description: addDesc(),
					UdpOptions: &core.UdpOptions{
						DestinationPortRange: &core.PortRange{Min: common.Int(minP), Max: common.Int(maxP)},
					},
				})
			}
			_, updErr := networkClient.UpdateSecurityList(ctx, core.UpdateSecurityListRequest{
				SecurityListId: sl.Id,
				UpdateSecurityListDetails: core.UpdateSecurityListDetails{
					IngressSecurityRules: newRules,
					EgressSecurityRules:  sl.EgressSecurityRules,
				},
				RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
			})
			if updErr != nil {
				printlnErr("添加安全规则失败", updErr.Error())
			} else {
				fmt.Printf("%s安全规则添加成功，已即时生效！%s\n", cGreen, cReset)
			}
			pauseEnter("按回车键刷新规则列表...")

		case "2":
			fmt.Printf("%s警告: 将允许 0.0.0.0/0 访问全部协议与全部端口（仍受服务器本地防火墙保护）。%s\n确定添加? (输入 y 并回车): ", cYellow, cReset)
			if !strings.EqualFold(readLine(), "y") {
				continue
			}
			newRules := append(rules, core.IngressSecurityRule{
				Protocol:    common.String("all"),
				Source:      common.String("0.0.0.0/0"),
				Description: common.String("oci-help allow all"),
			})
			_, updErr := networkClient.UpdateSecurityList(ctx, core.UpdateSecurityListRequest{
				SecurityListId: sl.Id,
				UpdateSecurityListDetails: core.UpdateSecurityListDetails{
					IngressSecurityRules: newRules,
					EgressSecurityRules:  sl.EgressSecurityRules,
				},
				RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
			})
			if updErr != nil {
				printlnErr("添加全放行规则失败", updErr.Error())
			} else {
				fmt.Printf("%s已添加全放行入站规则！%s\n", cGreen, cReset)
			}
			pauseEnter("按回车键刷新规则列表...")

		case "3":
			if len(rules) == 0 {
				fmt.Printf("%s当前没有可删除的规则。%s\n", cYellow, cReset)
				continue
			}
			fmt.Print("请输入要删除的规则序号 (直接回车取消): ")
			idxStr := readLine()
			if idxStr == "" {
				continue
			}
			idx, convErr := strconv.Atoi(idxStr)
			if convErr != nil || idx < 1 || idx > len(rules) {
				fmt.Printf("%s序号输入错误。%s\n", cRed, cReset)
				continue
			}
			r := rules[idx-1]
			fmt.Printf("确定删除序号 %d (%s %s 端口 %s)? (输入 y 并回车): ",
				idx, formatProtocolName(ptrStr(r.Protocol)), ptrStr(r.Source), formatIngressPortRange(r))
			if !strings.EqualFold(readLine(), "y") {
				continue
			}
			newRules := append(rules[:idx-1:idx-1], rules[idx:]...)
			_, updErr := networkClient.UpdateSecurityList(ctx, core.UpdateSecurityListRequest{
				SecurityListId: sl.Id,
				UpdateSecurityListDetails: core.UpdateSecurityListDetails{
					IngressSecurityRules: newRules,
					EgressSecurityRules:  sl.EgressSecurityRules,
				},
				RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
			})
			if updErr != nil {
				printlnErr("删除安全规则失败", updErr.Error())
			} else {
				fmt.Printf("%s删除成功！%s\n", cGreen, cReset)
			}
			pauseEnter("按回车键刷新规则列表...")

		default:
			fmt.Printf("%s输入错误。%s\n", cRed, cReset)
		}
	}
}

// ==================== 功能 B：预留公网 IP 池清理与换绑 ====================

func listReservedPublicIps() ([]core.PublicIp, error) {
	var all []core.PublicIp
	var nextPage *string
	for {
		req := core.ListPublicIpsRequest{
			Scope:           core.ListPublicIpsScopeRegion,
			CompartmentId:   common.String(oracle.Tenancy),
			Lifetime:        core.ListPublicIpsLifetimeReserved,
			Limit:           common.Int(100),
			Page:            nextPage,
			RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
		}
		resp, err := networkClient.ListPublicIps(ctx, req)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Items...)
		if resp.OpcNextPage == nil || len(resp.Items) == 0 {
			break
		}
		nextPage = resp.OpcNextPage
	}
	return all, nil
}

func getPrivateIpById(privId *string) (core.PrivateIp, error) {
	resp, err := networkClient.GetPrivateIp(ctx, core.GetPrivateIpRequest{
		PrivateIpId:     privId,
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	})
	return resp.PrivateIp, err
}

func manageReservedPublicIps() {
	for {
		fmt.Println("\n正在获取当前区域预留公网 IP 池...")
		pubIps, err := listReservedPublicIps()
		if err != nil {
			printlnErr("获取预留公网IP列表失败", err.Error())
			pauseEnter("按回车键返回主菜单...")
			return
		}
		if len(pubIps) == 0 {
			fmt.Printf("%s当前账号在 %s 暂无预留公网 IP。%s\n", cYellow, oracle.Region, cReset)
			pauseEnter("按回车键返回主菜单...")
			return
		}

		type pubRow struct {
			Pub      core.PublicIp
			IsIdle   bool
			BindDesc string
		}
		var rows []pubRow
		idleCount := 0
		for _, pub := range pubIps {
			row := pubRow{Pub: pub}
			entType := strings.ToUpper(string(pub.AssignedEntityType))
			entId := ""
			if pub.AssignedEntityId != nil && *pub.AssignedEntityId != "" {
				entId = *pub.AssignedEntityId
			} else if pub.PrivateIpId != nil && *pub.PrivateIpId != "" {
				entId = *pub.PrivateIpId
				entType = "PRIVATE_IP"
			}
			if entId == "" {
				row.IsIdle = true
				row.BindDesc = "闲置未绑定"
				idleCount++
			} else if entType == "PRIVATE_IP" {
				priv, pErr := getPrivateIpById(common.String(entId))
				if pErr == nil {
					tag := "附加"
					if priv.IsPrimary != nil && *priv.IsPrimary {
						tag = "主"
					}
					row.BindDesc = fmt.Sprintf("内网 %s (%s)", ptrStr(priv.IpAddress), tag)
				} else {
					row.BindDesc = "已绑定内网IP"
				}
			} else {
				row.BindDesc = "已绑定(" + entType + ")"
			}
			rows = append(rows, row)
		}

		fmt.Printf("\n%s预留公网 IP 池%s\n(当前账号: %s | 区域: %s)\n\n", cGreen, cReset, oracleSection.Name(), oracle.Region)
		fmt.Println("------------------------------------------------------------------")
		fmt.Printf("%s  %s  %s  %s\n", padRight("序号", 4), padRight("公网IP", 16), padRight("状态/绑定对象", 24), "名称")
		fmt.Println("------------------------------------------------------------------")
		for i, r := range rows {
			bindCol := padRight(r.BindDesc, 24)
			if r.IsIdle {
				bindCol = cYellow + bindCol + cReset
			}
			fmt.Printf("%s  %s  %s  %s\n",
				padRight(strconv.Itoa(i+1), 4),
				padRight(ptrStr(r.Pub.IpAddress), 16),
				bindCol,
				truncateWidth(ptrStr(r.Pub.DisplayName), 20))
		}
		fmt.Println("------------------------------------------------------------------")
		fmt.Printf("共 %d 个预留公网 IP（其中闲置未绑定: %d 个）\n\n", len(rows), idleCount)
		fmt.Printf("%s1: 一键释放全部闲置预留IP   2: 释放指定预留IP%s\n", cGreen, cReset)
		fmt.Printf("%s3: 解绑指定预留IP(回池)     4: 将指定预留IP换绑到实例内网IP%s\n", cGreen, cReset)
		fmt.Printf("%s0: 返回主菜单%s\n", cGreen, cReset)
		fmt.Print("\n请输入操作序号: ")
		op := readLine()
		if op == "" || op == "0" {
			return
		}

		switch op {
		case "1":
			if idleCount == 0 {
				fmt.Printf("%s没有闲置未绑定的预留公网 IP。%s\n", cGreen, cReset)
				time.Sleep(1 * time.Second)
				continue
			}
			fmt.Printf("确定释放全部 %d 个闲置预留公网 IP（释放后不可找回原 IP）? (输入 y 并回车): ", idleCount)
			if !strings.EqualFold(readLine(), "y") {
				continue
			}
			for _, r := range rows {
				if !r.IsIdle {
					continue
				}
				_, delErr := deletePublicIp(r.Pub.Id)
				if delErr != nil {
					printlnErr("释放 "+ptrStr(r.Pub.IpAddress)+" 失败", delErr.Error())
				} else {
					fmt.Printf("%s已释放: %s%s\n", cGreen, ptrStr(r.Pub.IpAddress), cReset)
				}
			}
			pauseEnter("按回车键刷新...")

		case "2":
			fmt.Print("请输入要删除释放的预留公网 IP 序号 (直接回车取消): ")
			idxStr := readLine()
			if idxStr == "" {
				continue
			}
			idx, convErr := strconv.Atoi(idxStr)
			if convErr != nil || idx < 1 || idx > len(rows) {
				fmt.Printf("%s序号输入错误。%s\n", cRed, cReset)
				continue
			}
			target := rows[idx-1]
			fmt.Printf("确定删除释放预留 IP [%s]（当前: %s）? (输入 y 并回车): ", ptrStr(target.Pub.IpAddress), target.BindDesc)
			if !strings.EqualFold(readLine(), "y") {
				continue
			}
			_, delErr := deletePublicIp(target.Pub.Id)
			if delErr != nil {
				printlnErr("释放预留公网IP失败", delErr.Error())
			} else {
				fmt.Printf("%s释放成功！%s\n", cGreen, cReset)
			}
			pauseEnter("按回车键刷新...")

		case "3":
			fmt.Print("请输入要解绑（退回预留池）的预留公网 IP 序号 (直接回车取消): ")
			idxStr := readLine()
			if idxStr == "" {
				continue
			}
			idx, convErr := strconv.Atoi(idxStr)
			if convErr != nil || idx < 1 || idx > len(rows) {
				fmt.Printf("%s序号输入错误。%s\n", cRed, cReset)
				continue
			}
			target := rows[idx-1]
			if target.IsIdle {
				fmt.Printf("%s该 IP 当前已处于未绑定状态。%s\n", cYellow, cReset)
				continue
			}
			fmt.Printf("确定解绑 [%s]（当前: %s）并退回预留池? (输入 y 并回车): ", ptrStr(target.Pub.IpAddress), target.BindDesc)
			if !strings.EqualFold(readLine(), "y") {
				continue
			}
			_, uErr := updatePublicIp(target.Pub.Id, common.String(""))
			if uErr != nil {
				printlnErr("解绑预留公网IP失败", uErr.Error())
			} else {
				fmt.Printf("%s解绑成功！该 IP 已回到预留池。%s\n", cGreen, cReset)
			}
			pauseEnter("按回车键刷新...")

		case "4":
			fmt.Print("请输入要换绑的预留公网 IP 序号 (直接回车取消): ")
			idxStr := readLine()
			if idxStr == "" {
				continue
			}
			idx, convErr := strconv.Atoi(idxStr)
			if convErr != nil || idx < 1 || idx > len(rows) {
				fmt.Printf("%s序号输入错误。%s\n", cRed, cReset)
				continue
			}
			targetPub := rows[idx-1]
			// 列出当前账号下所有实例的所有私有 IP 供选择
			var instances []core.Instance
			var nextPage *string
			for {
				insList, np, lErr := ListInstances(ctx, computeClient, nextPage)
				if lErr != nil {
					printlnErr("获取实例列表失败", lErr.Error())
					break
				}
				instances = append(instances, insList...)
				if np == nil || len(insList) == 0 {
					break
				}
				nextPage = np
			}
			type privTarget struct {
				InsName string
				Priv    core.PrivateIp
				CurPub  string
			}
			var targets []privTarget
			for _, ins := range instances {
				if ins.LifecycleState == core.InstanceLifecycleStateTerminated {
					continue
				}
				vnics, vErr := getInstanceVnics(ins.Id)
				if vErr != nil || len(vnics) == 0 {
					continue
				}
				vnic, pvErr := getPrimaryVnic(vnics)
				if pvErr != nil {
					continue
				}
				pairs, lpErr := listVnicIpPairs(vnic.Id)
				if lpErr != nil {
					continue
				}
				for _, pair := range pairs {
					curPub := "未绑定"
					if pair.HasPublic && pair.PublicIp.IpAddress != nil {
						curPub = *pair.PublicIp.IpAddress
					}
					targets = append(targets, privTarget{InsName: ptrStr(ins.DisplayName), Priv: pair.PrivateIp, CurPub: curPub})
				}
			}
			if len(targets) == 0 {
				fmt.Printf("%s未找到可绑定的实例内网 IP。%s\n", cYellow, cReset)
				pauseEnter("按回车键继续...")
				continue
			}
			fmt.Println("\n可选目标内网 IP:")
			fmt.Printf("%s  %s  %s  %s  %s\n", padRight("序号", 4), padRight("实例名称", 18), padRight("类型", 6), padRight("内网IP", 16), "当前公网IP")
			fmt.Println("------------------------------------------------------------------")
			for i, t := range targets {
				tp := "附加"
				if t.Priv.IsPrimary != nil && *t.Priv.IsPrimary {
					tp = "主"
				}
				fmt.Printf("%s  %s  %s  %s  %s\n",
					padRight(strconv.Itoa(i+1), 4),
					padRight(truncateWidth(t.InsName, 18), 18),
					padRight(tp, 6),
					padRight(ptrStr(t.Priv.IpAddress), 16),
					t.CurPub)
			}
			fmt.Print("\n请输入目标内网 IP 序号 (直接回车取消): ")
			tStr := readLine()
			if tStr == "" {
				continue
			}
			tIdx, tConvErr := strconv.Atoi(tStr)
			if tConvErr != nil || tIdx < 1 || tIdx > len(targets) {
				fmt.Printf("%s序号输入错误。%s\n", cRed, cReset)
				continue
			}
			dest := targets[tIdx-1]
			fmt.Printf("确定将预留公网 IP [%s] 绑定到实例 [%s] 的内网 IP [%s]? (注意: 如该预留IP原已绑定其他机器会自动转移)(输入 y 并回车): ",
				ptrStr(targetPub.Pub.IpAddress), dest.InsName, ptrStr(dest.Priv.IpAddress))
			if !strings.EqualFold(readLine(), "y") {
				continue
			}
			_, uErr := updatePublicIp(targetPub.Pub.Id, dest.Priv.Id)
			if uErr != nil {
				printlnErr("换绑预留公网IP失败", uErr.Error())
			} else {
				fmt.Printf("%s换绑成功！%s <==> %s%s\n", cGreen, ptrStr(targetPub.Pub.IpAddress), ptrStr(dest.Priv.IpAddress), cReset)
			}
			pauseEnter("按回车键刷新...")

		default:
			fmt.Printf("%s输入错误。%s\n", cRed, cReset)
		}
	}
}

// ==================== 功能 C：账号配额与剩余额度查询 ====================

func getLimitsClient() (limits.LimitsClient, error) {
	client, err := limits.NewLimitsClientWithConfigurationProvider(provider)
	if err != nil {
		return client, err
	}
	setProxyOrNot(&client.BaseClient)
	return client, nil
}

func showAccountLimits() {
	fmt.Println("\n正在查询账号配额与剩余额度...")
	lc, err := getLimitsClient()
	if err != nil {
		printlnErr("创建 Limits 客户端失败", err.Error())
		pauseEnter("按回车键返回主菜单...")
		return
	}

	// 动态获取可用服务名，防止服务名差异报错
	var svcNames []string
	var nextPage *string
	for {
		resp, lErr := lc.ListServices(ctx, limits.ListServicesRequest{
			CompartmentId:   common.String(oracle.Tenancy),
			Limit:           common.Int(100),
			Page:            nextPage,
			RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
		})
		if lErr != nil {
			printlnErr("获取服务列表失败", lErr.Error())
			pauseEnter("按回车键返回主菜单...")
			return
		}
		for _, s := range resp.Items {
			if s.Name != nil && *s.Name != "" {
				svcNames = append(svcNames, *s.Name)
			}
		}
		if resp.OpcNextPage == nil || len(resp.Items) == 0 {
			break
		}
		nextPage = resp.OpcNextPage
	}

	targetSvcs := make([]string, 0)
	for _, s := range svcNames {
		sl := strings.ToLower(s)
		if sl == "compute" || sl == "vcn" || sl == "block-storage" || sl == "virtual-network" {
			targetSvcs = append(targetSvcs, s)
		}
	}

	keywords := []string{
		"reserved-public-ip",
		"public-ip",
		"vcn-count",
		"standard-a1-core",
		"standard-a1-memory",
		"standard-e2-micro",
		"total-storage-gb",
		"volume-count",
		"boot-volume",
	}

	printServiceLimits := func(svc string, filterKeywords bool) int {
		shown := 0
		var page *string
		for {
			resp, lErr := lc.ListLimitValues(ctx, limits.ListLimitValuesRequest{
				CompartmentId:   common.String(oracle.Tenancy),
				ServiceName:     common.String(svc),
				Limit:           common.Int(100),
				Page:            page,
				RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
			})
			if lErr != nil {
				printlnErr("查询服务配额失败("+svc+")", lErr.Error())
				break
			}
			for _, lv := range resp.Items {
				name := ptrStr(lv.Name)
				if filterKeywords {
					matched := false
					nl := strings.ToLower(name)
					for _, kw := range keywords {
						if strings.Contains(nl, kw) {
							matched = true
							break
						}
					}
					if !matched {
						continue
					}
				}
				var adPtr *string
				adLabel := "区域"
				if strings.EqualFold(string(lv.ScopeType), "AD") && lv.AvailabilityDomain != nil && *lv.AvailabilityDomain != "" {
					adPtr = lv.AvailabilityDomain
					adParts := strings.Split(*lv.AvailabilityDomain, ":")
					adLabel = adParts[len(adParts)-1]
				} else if strings.EqualFold(string(lv.ScopeType), "GLOBAL") {
					adLabel = "全局"
				}
				limitVal := "-"
				if lv.Value != nil {
					limitVal = strconv.FormatInt(*lv.Value, 10)
				}
				usedStr := "-"
				availStr := "-"
				raResp, raErr := lc.GetResourceAvailability(ctx, limits.GetResourceAvailabilityRequest{
					CompartmentId:      common.String(oracle.Tenancy),
					ServiceName:        common.String(svc),
					LimitName:          lv.Name,
					AvailabilityDomain: adPtr,
				})
				if raErr == nil {
					if raResp.ResourceAvailability.Used != nil {
						usedStr = strconv.FormatInt(*raResp.ResourceAvailability.Used, 10)
					}
					if raResp.ResourceAvailability.Available != nil {
						availStr = strconv.FormatInt(*raResp.ResourceAvailability.Available, 10)
					}
				}
				fmt.Printf("%s  %s  %s  %s  %s  %s\n",
					padRight(svc, 13),
					padRight(truncateWidth(name, 30), 30),
					padRight(truncateWidth(adLabel, 14), 14),
					padRight(limitVal, 6),
					padRight(usedStr, 5),
					availStr)
				shown++
			}
			if resp.OpcNextPage == nil || len(resp.Items) == 0 {
				break
			}
			page = resp.OpcNextPage
		}
		return shown
	}

	fmt.Printf("\n%s账号常用配额与剩余额度%s\n(当前账号: %s | 区域: %s)\n\n", cGreen, cReset, oracleSection.Name(), oracle.Region)
	fmt.Println("----------------------------------------------------------------------------")
	fmt.Printf("%s  %s  %s  %s  %s  %s\n",
		padRight("服务", 13),
		padRight("配额项", 30),
		padRight("范围", 14),
		padRight("上限", 6),
		padRight("已用", 5),
		"剩余")
	fmt.Println("----------------------------------------------------------------------------")
	totalShown := 0
	for _, svc := range targetSvcs {
		totalShown += printServiceLimits(svc, true)
	}
	if totalShown == 0 {
		fmt.Println("未匹配到常用关键字配额，可输入服务名查看完整明细。")
	}
	fmt.Println("----------------------------------------------------------------------------")
	fmt.Print("\n如需查看某个服务的全部配额，请输入服务名 (如 compute / vcn / block-storage，直接回车返回): ")
	customSvc := readLine()
	if customSvc != "" {
		fmt.Printf("\n%s服务 [%s] 全部配额明细%s\n", cCyan, customSvc, cReset)
		fmt.Println("----------------------------------------------------------------------------")
		printServiceLimits(customSvc, false)
		fmt.Println("----------------------------------------------------------------------------")
		pauseEnter("\n按回车键返回主菜单...")
	}
}

// ==================== 功能 D：当月账单费用查询 ====================

func getHomeRegionName() (string, error) {
	resp, err := identityClient.ListRegionSubscriptions(ctx, identity.ListRegionSubscriptionsRequest{
		TenancyId:       common.String(oracle.Tenancy),
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	})
	if err != nil {
		return "", err
	}
	for _, sub := range resp.Items {
		if sub.IsHomeRegion != nil && *sub.IsHomeRegion && sub.RegionName != nil && *sub.RegionName != "" {
			return *sub.RegionName, nil
		}
	}
	return oracle.Region, nil
}

func showCurrentMonthCost() {
	fmt.Println("\n正在查询账号主区域与当月实时账单...")
	homeRegion, hrErr := getHomeRegionName()
	if hrErr != nil {
		printlnErr("获取主区域失败，尝试使用当前区域查询", hrErr.Error())
		homeRegion = oracle.Region
	}

	uc, err := usageapi.NewUsageapiClientWithConfigurationProvider(provider)
	if err != nil {
		printlnErr("创建 UsageAPI 客户端失败", err.Error())
		pauseEnter("按回车键返回主菜单...")
		return
	}
	setProxyOrNot(&uc.BaseClient)
	uc.SetRegion(homeRegion)

	nowUTC := time.Now().UTC()
	startUTC := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	endUTC := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)

	req := usageapi.RequestSummarizedUsagesRequest{
		RequestSummarizedUsagesDetails: usageapi.RequestSummarizedUsagesDetails{
			TenantId:         common.String(oracle.Tenancy),
			TimeUsageStarted: &common.SDKTime{Time: startUTC},
			TimeUsageEnded:   &common.SDKTime{Time: endUTC},
			Granularity:      usageapi.RequestSummarizedUsagesDetailsGranularityEnum("MONTHLY"),
			QueryType:        usageapi.RequestSummarizedUsagesDetailsQueryTypeEnum("COST"),
			GroupBy:          []string{"service"},
		},
		RequestMetadata: getCustomRequestMetadataWithRetryPolicy(),
	}

	resp, err := uc.RequestSummarizedUsages(ctx, req)
	if err != nil {
		printlnErr("查询当月账单失败（纯免费号或无权限可能返回空/拒绝访问）", err.Error())
		pauseEnter("按回车键返回主菜单...")
		return
	}

	fmt.Printf("\n%s当月账单费用汇总%s\n(当前账号: %s | 主区域: %s)\n", cGreen, cReset, oracleSection.Name(), homeRegion)
	fmt.Printf("统计区间(UTC): %s ~ %s\n\n", startUTC.Format("2006-01-02"), endUTC.Format("2006-01-02"))
	fmt.Println("----------------------------------------------------")
	fmt.Printf("%s  %s  %s\n", padRight("服务类别", 26), padRight("金额", 14), "币种")
	fmt.Println("----------------------------------------------------")

	var total float64
	currency := ""
	items := resp.UsageAggregation.Items
	if len(items) == 0 {
		fmt.Println("暂无产生计费记录 (当前消费可视为 0.00)")
	} else {
		for _, item := range items {
			svc := ptrStr(item.Service)
			var amt float64
			if item.ComputedAmount != nil {
				amt = float64(*item.ComputedAmount)
			}
			cur := ptrStr(item.Currency)
			if currency == "" && cur != "-" {
				currency = cur
			}
			total += amt
			fmt.Printf("%s  %s  %s\n", padRight(truncateWidth(svc, 26), 26), padRight(fmt.Sprintf("%.4f", amt), 14), cur)
		}
	}
	fmt.Println("----------------------------------------------------")
	if currency == "" {
		currency = "USD"
	}
	if total > 0 {
		fmt.Printf("%s本月合计: %.4f %s（请留意是否有非预期计费项！）%s\n", cYellow, total, currency, cReset)
	} else {
		fmt.Printf("%s本月合计: %.4f %s%s\n", cGreen, total, currency, cReset)
	}
	pauseEnter("\n按回车键返回主菜单...")
}

// ==================== 功能 E：免 SSH 远程下发命令 ====================

func getAgentClient() (computeinstanceagent.ComputeInstanceAgentClient, error) {
	client, err := computeinstanceagent.NewComputeInstanceAgentClientWithConfigurationProvider(provider)
	if err != nil {
		return client, err
	}
	setProxyOrNot(&client.BaseClient)
	return client, nil
}

// 构造非交互式 Netplan 应用脚本（使用 netplan generate + apply，避免 netplan try 等待回车超时）
func buildNetplanApplyScript(privIps []string) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString(`IFACE=$(ip -4 -o addr show | awk '/inet 10\.0\./{print $2; exit}')` + "\n")
	b.WriteString(`MASK=$(ip -4 -o addr show | awk '/inet 10\.0\./{split($4,a,"/"); print a[2]; exit}')` + "\n")
	b.WriteString(`if [ -z "$IFACE" ] || [ -z "$MASK" ]; then echo "未能识别 10.0.x.x 主网卡或掩码"; exit 1; fi` + "\n")
	b.WriteString(`if [ ! -f /etc/netplan/60-secondary-ips.yaml ]; then printf "network:\n  version: 2\n  ethernets:\n    %s:\n      dhcp4: true\n      addresses:\n" "$IFACE" | sudo tee /etc/netplan/60-secondary-ips.yaml > /dev/null; fi` + "\n")
	for _, ip := range privIps {
		b.WriteString(fmt.Sprintf(`sudo grep -q "%s/" /etc/netplan/60-secondary-ips.yaml || echo "        - %s/${MASK}" | sudo tee -a /etc/netplan/60-secondary-ips.yaml > /dev/null`+"\n", ip, ip))
	}
	b.WriteString("sudo chmod 600 /etc/netplan/60-secondary-ips.yaml\n")
	b.WriteString("sudo netplan generate\n")
	b.WriteString("sudo netplan apply\n")
	b.WriteString("sleep 2\n")
	b.WriteString("echo '=== 当前 Netplan ==='\n")
	b.WriteString("sudo cat /etc/netplan/60-secondary-ips.yaml\n")
	b.WriteString("echo '=== 出口公网IP验证 ==='\n")
	b.WriteString(fmt.Sprintf("for ip in %s; do\n", strings.Join(privIps, " ")))
	b.WriteString(`  printf "%-15s -> %s\n" "$ip" "$(curl -s --interface "$ip" --max-time 4 https://api.ipify.org || echo '无法出网')"` + "\n")
	b.WriteString("done\n")
	return b.String()
}

func executeAndPrintAgentCommand(ins core.Instance, displayName string, script string, timeoutSec int) {
	if ins.AgentConfig != nil && ins.AgentConfig.IsManagementDisabled != nil && *ins.AgentConfig.IsManagementDisabled {
		fmt.Printf("%s提示: 当前实例的 Oracle Cloud Agent 管理插件已禁用，无法免SSH下发命令。%s\n", cRed, cReset)
		return
	}
	ac, err := getAgentClient()
	if err != nil {
		printlnErr("创建云助手客户端失败", err.Error())
		return
	}
	compId := ins.CompartmentId
	if compId == nil || *compId == "" {
		compId = common.String(oracle.Tenancy)
	}
	if timeoutSec < 30 {
		timeoutSec = 30
	}
	fmt.Printf("\n正在下发远程命令 [%s] 到实例 [%s] ...\n", displayName, ptrStr(ins.DisplayName))
	createResp, err := ac.CreateInstanceAgentCommand(ctx, computeinstanceagent.CreateInstanceAgentCommandRequest{
		CreateInstanceAgentCommandDetails: computeinstanceagent.CreateInstanceAgentCommandDetails{
			CompartmentId:             compId,
			DisplayName:               common.String(displayName),
			ExecutionTimeOutInSeconds: common.Int(timeoutSec),
			Target: &computeinstanceagent.InstanceAgentCommandTarget{
				InstanceId: ins.Id,
			},
			Content: &computeinstanceagent.InstanceAgentCommandContent{
				Source: computeinstanceagent.InstanceAgentCommandSourceViaTextDetails{
					Text: common.String(script),
				},
				Output: computeinstanceagent.InstanceAgentCommandOutputViaTextDetails{},
			},
		},
	})
	if err != nil {
		printlnErr("下发命令失败", err.Error())
		return
	}
	cmdId := createResp.InstanceAgentCommand.Id
	fmt.Println("命令已下发，正在等待服务器 Oracle Cloud Agent 执行返回（通常 5~25 秒）...")

	deadline := time.Now().Add(time.Duration(timeoutSec+30) * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(3 * time.Second)
		execResp, eErr := ac.GetInstanceAgentCommandExecution(ctx, computeinstanceagent.GetInstanceAgentCommandExecutionRequest{
			InstanceAgentCommandId: cmdId,
			InstanceId:             ins.Id,
		})
		if eErr != nil {
			if se, ok := common.IsServiceError(eErr); ok && se.GetHTTPStatusCode() == 404 {
				fmt.Print(".")
				continue
			}
			fmt.Println()
			printlnErr("查询命令执行结果失败", eErr.Error())
			return
		}
		ex := execResp.InstanceAgentCommandExecution
		state := strings.ToUpper(string(ex.LifecycleState))
		if state == "ACCEPTED" || state == "IN_PROGRESS" || state == "" {
			fmt.Print(".")
			continue
		}
		fmt.Printf("\n%s执行完成，状态: %s (投递状态: %s)%s\n", cCyan, state, string(ex.DeliveryState), cReset)
		fmt.Println("----------------------------------------")
		if ex.Content != nil {
			switch out := ex.Content.(type) {
			case computeinstanceagent.InstanceAgentCommandExecutionOutputViaTextDetails:
				if out.ExitCode != nil {
					fmt.Printf("退出码: %d\n", *out.ExitCode)
				}
				if out.Message != nil && *out.Message != "" {
					fmt.Printf("信息: %s\n", *out.Message)
				}
				if out.Text != nil && *out.Text != "" {
					fmt.Println(strings.TrimSpace(*out.Text))
				}
			case *computeinstanceagent.InstanceAgentCommandExecutionOutputViaTextDetails:
				if out != nil {
					if out.ExitCode != nil {
						fmt.Printf("退出码: %d\n", *out.ExitCode)
					}
					if out.Message != nil && *out.Message != "" {
						fmt.Printf("信息: %s\n", *out.Message)
					}
					if out.Text != nil && *out.Text != "" {
						fmt.Println(strings.TrimSpace(*out.Text))
					}
				}
			default:
				fmt.Printf("输出内容: %v\n", ex.Content)
			}
		} else {
			fmt.Println("(无文本输出)")
		}
		fmt.Println("----------------------------------------")
		return
	}
	fmt.Printf("\n%s等待命令执行结果超时，请稍后重试或确认服务器 Run Command 插件运行正常。%s\n", cYellow, cReset)
}

func manageRunCommand(ins core.Instance) {
	for {
		fmt.Printf("\n%s免 SSH 远程下发命令 (Oracle Cloud Agent)%s\n(实例: %s | 状态: %s)\n\n",
			cGreen, cReset, ptrStr(ins.DisplayName), strings.TrimSpace(getInstanceState(ins.LifecycleState)))
		fmt.Printf("%s1.%s 查看当前网卡与全部 IP (ip -4 addr)\n", cCyan, cReset)
		fmt.Printf("%s2.%s 查看 Netplan 附加 IP 配置\n", cCyan, cReset)
		fmt.Printf("%s3.%s 查看监听端口与防火墙状态 (ss / ufw)\n", cCyan, cReset)
		fmt.Printf("%s4.%s 重启 3X-UI / x-ui 服务\n", cCyan, cReset)
		fmt.Printf("%s5.%s 救砖: 临时关闭 ufw 防火墙并允许 SSH(22)\n", cCyan, cReset)
		fmt.Printf("%s6.%s 自定义输入单行 Shell 命令执行\n", cCyan, cReset)
		fmt.Printf("%s0.%s 返回实例详情\n", cCyan, cReset)
		fmt.Print("\n请选择操作序号: ")
		op := readLine()
		if op == "" || op == "0" {
			return
		}
		switch op {
		case "1":
			executeAndPrintAgentCommand(ins, "check-ip", "ip -4 -br addr", 60)
		case "2":
			executeAndPrintAgentCommand(ins, "check-netplan", "sudo ls -la /etc/netplan && sudo cat /etc/netplan/60-secondary-ips.yaml 2>&1 || true", 60)
		case "3":
			executeAndPrintAgentCommand(ins, "check-ports", "sudo ss -tulnp | head -n 40; echo '---UFW---'; sudo ufw status 2>&1 || true", 60)
		case "4":
			fmt.Print("确定重启 x-ui 服务? (输入 y 并回车): ")
			if strings.EqualFold(readLine(), "y") {
				executeAndPrintAgentCommand(ins, "restart-xui", "sudo systemctl restart x-ui && sudo systemctl status x-ui --no-pager | head -n 15", 60)
			}
		case "5":
			fmt.Printf("%s将执行: 关闭 ufw 并清空拦截规则以恢复 SSH 访问。%s\n确定执行? (输入 y 并回车): ", cYellow, cReset)
			if strings.EqualFold(readLine(), "y") {
				executeAndPrintAgentCommand(ins, "rescue-fw", "sudo ufw allow 22/tcp 2>&1 || true; sudo ufw disable 2>&1 || true; sudo iptables -P INPUT ACCEPT; sudo iptables -F", 60)
			}
		case "6":
			fmt.Print("请输入要执行的 Shell 命令 (直接回车取消): ")
			customCmd := readLine()
			if customCmd == "" {
				continue
			}
			fmt.Printf("确定在实例 [%s] 上执行:\n  %s\n(输入 y 并回车): ", ptrStr(ins.DisplayName), customCmd)
			if strings.EqualFold(readLine(), "y") {
				executeAndPrintAgentCommand(ins, "custom-cmd", customCmd, 90)
			}
		default:
			fmt.Printf("%s输入错误。%s\n", cRed, cReset)
			continue
		}
		pauseEnter("\n按回车键继续...")
	}
}
